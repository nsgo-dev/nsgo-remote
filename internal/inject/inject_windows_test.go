package inject

import (
	"testing"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/windows"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// TestWinKeys checks that Windows takes every key of a full PC keyboard,
// each by a scan code of its own.
func TestWinKeys(t *testing.T) {
	has := func(u Usage) bool {
		_, scan := winKeys[u]
		_, vk := winVirtualKeys[u]
		if scan && vk {
			t.Errorf("usage %#x is both a scan code and a virtual key", u)
		}
		return scan || vk
	}
	for u := KeyA; u <= KeyF24; u++ {
		if !has(u) {
			t.Errorf("usage %#x has no Windows key", u)
		}
	}
	for u := KeyLeftCtrl; u <= KeyRightGUI; u++ {
		if !has(u) {
			t.Errorf("modifier %#x has no Windows key", u)
		}
	}
	seen := map[uint16]Usage{}
	for u, scan := range winKeys {
		if other, ok := seen[scan]; ok && u != KeyNonUSHash && other != KeyNonUSHash {
			t.Errorf("usages %#x and %#x are both scan code %#x", u, other, scan)
		}
		seen[scan] = u
	}
}

// TestAbsolute checks that every pixel's coordinate maps back to it as
// Windows maps them.
func TestAbsolute(t *testing.T) {
	for _, size := range []int{1, 768, 1080, 1440, 2160, 2560, 3840, 7680} {
		for v := range size {
			if got := int(absolute(v, size)) * size / 65536; got != v {
				t.Fatalf("pixel %d of %d maps to %d", v, size, got)
			}
		}
		if got := absolute(size+10, size); int(got)*size/65536 != size-1 {
			t.Errorf("a pixel past %d is not clamped to the last", size)
		}
		if got := absolute(-5, size); got != 0 {
			t.Errorf("a pixel before 0 maps to %d", got)
		}
	}
}

// TestInputLayout checks INPUT's layout against WinUser.h's on 64-bit
// Windows.
func TestInputLayout(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("the sizes are 64-bit Windows'")
	}
	var in input
	if s, o := unsafe.Sizeof(in), unsafe.Offsetof(in.mi); s != 40 || o != 8 {
		t.Errorf("INPUT is %d bytes with its union at %d, want 40 and 8", s, o)
	}
	var k keyInput
	if s, o := unsafe.Sizeof(k), unsafe.Offsetof(k.extra); s != 24 || o != 16 {
		t.Errorf("KEYBDINPUT is %d bytes with dwExtraInfo at %d, want 24 and 16", s, o)
	}
	if s := unsafe.Sizeof(cursorInfo{}); s != 24 {
		t.Errorf("CURSORINFO is %d bytes, want 24", s)
	}
}

func TestPointerInputs(t *testing.T) {
	// Normal visible cursor: only absolute move + button transition.
	got := pointerInputs(100, 200, 1920, 1080, 0, server.ButtonLeft, false, false)
	if len(got) != 2 {
		t.Fatalf("len(inputs) = %d, want 2", len(got))
	}
	if got[0].mi.flags != mouseMove|mouseAbsolute || got[0].mi.dx != absolute(100, 1920) || got[0].mi.dy != absolute(200, 1080) {
		t.Errorf("move = %+v, want absolute (%d,%d)", got[0].mi, absolute(100, 1920), absolute(200, 1080))
	}
	if got[1].mi.flags != leftDown {
		t.Errorf("button = %+v, want leftDown", got[1].mi)
	}

	// Hidden/suppressed cursor: relative wake move precedes absolute move in the same batch.
	got = pointerInputs(100, 200, 1920, 1080, server.ButtonLeft, 0, true, false)
	if len(got) != 3 {
		t.Fatalf("len(inputs) = %d, want 3", len(got))
	}
	if got[0].mi.flags != mouseMove || got[0].mi.dx != 1 || got[0].mi.dy != 0 {
		t.Errorf("wake = %+v, want relative (1,0)", got[0].mi)
	}
	if got[1].mi.flags != mouseMove|mouseAbsolute || got[1].mi.dx != absolute(100, 1920) || got[1].mi.dy != absolute(200, 1080) {
		t.Errorf("move = %+v, want absolute (%d,%d)", got[1].mi, absolute(100, 1920), absolute(200, 1080))
	}
	if got[2].mi.flags != leftUp {
		t.Errorf("button = %+v, want leftUp", got[2].mi)
	}
}

func TestDeltaInputs(t *testing.T) {
	// A move and a press: one relative move, never absolute nor a wake,
	// then the button.
	got := deltaInputs(-7, 12, server.ButtonRight, server.ButtonRight|server.ButtonLeft)
	if len(got) != 2 {
		t.Fatalf("len(inputs) = %d, want 2", len(got))
	}
	if got[0].kind != inputMouse || got[0].mi.flags != mouseMove || got[0].mi.dx != -7 || got[0].mi.dy != 12 {
		t.Errorf("move = %+v, want relative (-7,12)", got[0].mi)
	}
	if got[1].mi.flags != leftDown {
		t.Errorf("button = %+v, want leftDown", got[1].mi)
	}

	// Buttons alone change in place, without a move.
	got = deltaInputs(0, 0, server.ButtonRight|server.ButtonBack, 0)
	if len(got) != 2 || got[0].mi.flags != rightUp || got[1].mi.flags != mouseXUp || got[1].mi.data != xButton1 {
		t.Errorf("releases = %+v, want rightUp then XUp of X1", got)
	}

	// Nothing changed: nothing to send.
	if got := deltaInputs(0, 0, server.ButtonLeft, server.ButtonLeft); len(got) != 0 {
		t.Errorf("inputs = %+v, want none", got)
	}
}

func TestWinInjectorPointerDelta(t *testing.T) {
	var batches [][]input
	in := &winInjector{
		nowFn:           func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
		wakeDisplayFn:   func() {},
		attachDesktopFn: func() (string, bool, error) { return "Default", false, nil },
		sendInputFn: func(inputs ...input) uint32 {
			batches = append(batches, append([]input(nil), inputs...))
			return uint32(len(inputs))
		},
		cursorHiddenFn: func() bool { return true },
		screenSizeFn:   func() (int, int) { return 1920, 1080 },
		setCursorPosFn: func(int, int) { t.Error("a delta placed the cursor") },
	}
	defer in.close()
	var _ server.PointerDeltaInjector = in

	// Buttons pressed by an absolute move carry over to deltas and back.
	in.Pointer(100, 200, server.ButtonRight)
	in.PointerDelta(5, -3, server.ButtonRight)
	in.PointerDelta(0, 0, 0)
	in.Pointer(100, 200, 0)
	if len(batches) != 4 {
		t.Fatalf("%d batches, want 4", len(batches))
	}
	if b := batches[1]; len(b) != 1 || b[0].mi.flags != mouseMove || b[0].mi.dx != 5 || b[0].mi.dy != -3 {
		t.Errorf("delta batch = %+v, want one relative move (5,-3)", b)
	}
	if b := batches[2]; len(b) != 1 || b[0].mi.flags != rightUp {
		t.Errorf("release batch = %+v, want rightUp", b)
	}
	for _, in := range batches[3] {
		if in.mi.flags&(rightDown|rightUp) != 0 {
			t.Errorf("the absolute move after the release changed the right button: %+v", batches[3])
		}
	}
}

func TestWinInjectorDesktopFollowAndSAS(t *testing.T) {
	getCurrentTID := windows.Kernel32.NewProc("GetCurrentThreadId")
	curTID := func() uintptr {
		r, _, _ := getCurrentTID.Call()
		return r
	}

	var (
		tids        = map[uintptr]bool{}
		wakeCalls   int
		attachCalls int
		sasCalls    int
		sendCalls   int
		failFirst   = true
		switched    bool
	)
	in := &winInjector{
		nowFn: func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
		wakeDisplayFn: func() {
			tids[curTID()] = true
			wakeCalls++
		},
		attachDesktopFn: func() (string, bool, error) {
			tids[curTID()] = true
			attachCalls++
			if !switched && sendCalls > 0 {
				switched = true
				return "Winlogon", true, nil
			}
			return "Default", false, nil
		},
		sendInputFn: func(inputs ...input) uint32 {
			tids[curTID()] = true
			sendCalls++
			if failFirst {
				failFirst = false
				return 0 // trigger re-attach + retry
			}
			return uint32(len(inputs))
		},
		cursorHiddenFn: func() bool {
			tids[curTID()] = true
			return false
		},
		screenSizeFn: func() (int, int) {
			tids[curTID()] = true
			return 1920, 1080
		},
		setCursorPosFn: func(int, int) {
			tids[curTID()] = true
		},
		sendSASFn: func() error {
			tids[curTID()] = true
			sasCalls++
			return nil
		},
	}
	defer in.close()

	var _ server.SASInjector = in

	// First Key triggers SendInput failure -> re-attach returns changed=true -> retries SendInput.
	in.Key(KeyA, true)
	if sendCalls != 2 {
		t.Errorf("sendCalls = %d, want 2 (initial + retry after desktop switch)", sendCalls)
	}
	in.Text("hi")
	in.Pointer(100, 200, server.ButtonLeft)
	in.Wheel(0, 120)
	in.SendSAS()

	if wakeCalls != 1 {
		t.Errorf("wakeCalls = %d, want 1 (throttled within wakeDisplayInterval)", wakeCalls)
	}
	if attachCalls < 5 {
		t.Errorf("attachCalls = %d, want at least 5", attachCalls)
	}
	if sasCalls != 1 {
		t.Errorf("sasCalls = %d, want 1", sasCalls)
	}
	if len(tids) != 1 {
		t.Errorf("injector ran on %d OS threads, want 1 dedicated thread", len(tids))
	}
}

// TestWinInjectorReleaseAll releases the held buttons, then the held keys
// newest first, and nothing when nothing is held.
func TestWinInjectorReleaseAll(t *testing.T) {
	var batches [][]input
	in := &winInjector{
		nowFn:           func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
		wakeDisplayFn:   func() {},
		attachDesktopFn: func() (string, bool, error) { return "Default", false, nil },
		sendInputFn: func(inputs ...input) uint32 {
			batches = append(batches, append([]input(nil), inputs...))
			return uint32(len(inputs))
		},
		cursorHiddenFn: func() bool { return false },
		screenSizeFn:   func() (int, int) { return 1920, 1080 },
		setCursorPosFn: func(int, int) {},
	}
	defer in.close()
	var _ server.ReleaseInjector = in

	in.ReleaseAll()
	if len(batches) != 0 {
		t.Fatalf("releasing nothing sent %+v", batches)
	}
	in.Key(KeyLeftCtrl, true)
	in.Key(KeyA, true)
	in.Key(KeyA, false)
	in.Key(KeyLeftShift, true)
	in.Pointer(100, 200, server.ButtonLeft|server.ButtonBack)
	batches = nil
	in.ReleaseAll()
	if len(batches) != 3 {
		t.Fatalf("%d batches, want the buttons' then a key's each: %+v", len(batches), batches)
	}
	if b := batches[0]; len(b) != 2 || b[0].mi.flags != leftUp || b[1].mi.flags != mouseXUp || b[1].mi.data != xButton1 {
		t.Errorf("button batch = %+v, want leftUp then XUp of X1", b)
	}
	for i, usage := range []Usage{KeyLeftShift, KeyLeftCtrl} {
		k := (*keyInput)(unsafe.Pointer(&batches[1+i][0].mi))
		if len(batches[1+i]) != 1 || k.scan != winKeys[usage]&0xFF || k.flags&keyUp == 0 {
			t.Errorf("key batch %d = %+v, want the release of %#x", i, *k, usage)
		}
	}

	batches = nil
	in.ReleaseAll()
	in.Pointer(100, 200, 0)
	if len(batches) != 1 || len(batches[0]) != 1 {
		t.Errorf("after the release, released again or moved with button changes: %+v", batches)
	}
}

// With a selector, the pointer lands on the display shown, across the
// virtual desktop of every monitor.
func TestPointerOnShownDisplay(t *testing.T) {
	list := []display.Info{
		{ID: "a", Primary: true, Bounds: display.Rect{W: 1920, H: 1080}, Width: 1920, Height: 1080},
		{ID: "b", Bounds: display.Rect{X: -1280, Y: 100, W: 1280, H: 1024}, Width: 1280, Height: 1024},
	}
	sel := display.NewSelector(func() ([]display.Info, error) { return list, nil })
	p := placer{sel: sel, virtualScreenFn: func() (int, int, int, int) { return -1280, 0, 3200, 1124 }}
	primary := func() (int, int) { return 1920, 1080 }
	sel.Show("b")
	if px, py, w, h, ox, oy, virtual := p.place(10, 20, primary); px != 10 || py != 120 || w != 3200 || h != 1124 || ox != -1280 || oy != 0 || !virtual {
		t.Errorf("b's 10,20 at %d,%d of %dx%d at %d,%d %v", px, py, w, h, ox, oy, virtual)
	}
	sel.Show(display.AllDisplays)
	// The picture of all starts with b, left of the primary display.
	if px, py, _, _, _, _, _ := p.place(1280+5, 7, primary); px != 1285 || py != 7 {
		t.Errorf("a's 5,7 at %d,%d", px, py)
	}
	if px, py, w, h, _, _, virtual := (placer{}).place(10, 20, primary); px != 10 || py != 20 || w != 1920 || h != 1080 || virtual {
		t.Errorf("without a selector: %d,%d of %dx%d %v", px, py, w, h, virtual)
	}
	in := pointerInputs(1285, 7, 3200, 1124, 0, 0, false, true)
	if in[0].mi.flags != mouseMove|mouseAbsolute|mouseVirtualDesk {
		t.Errorf("flags %#x, want the virtual desktop's", in[0].mi.flags)
	}
}
