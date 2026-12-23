package inject

import (
	"bytes"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-remote/internal/clipboard"
	"github.com/nsgo-dev/nsgo-remote/internal/windows"
	"github.com/nsgo-dev/nsgo-remote/server"
)

var (
	createWindowEx     = windows.User32.NewProc("CreateWindowExW")
	destroyWindow      = windows.User32.NewProc("DestroyWindow")
	getMessage         = windows.User32.NewProc("GetMessageW")
	dispatchMessage    = windows.User32.NewProc("DispatchMessageW")
	translateMessage   = windows.User32.NewProc("TranslateMessage")
	postThreadMessage  = windows.User32.NewProc("PostThreadMessageW")
	sendMessage        = windows.User32.NewProc("SendMessageW")
	setForeground      = windows.User32.NewProc("SetForegroundWindow")
	getCursorPos       = windows.User32.NewProc("GetCursorPos")
	immAssociate       = syscall.NewLazyDLL("imm32.dll").NewProc("ImmAssociateContext")
	getCurrentThreadID = windows.Kernel32.NewProc("GetCurrentThreadId")
)

// TestWindowsInjectSequence types, pastes, clicks, moves and scrolls into
// an edit window of its own through the backend NSGO_REMOTE_INJECT names,
// hid (the default) or sendinput, as a workload to trace win32k's input
// events on. With the HID backend it checks the clipboard gets back what
// it held. Run it elevated in the desktop's session with
// NSGO_REMOTE_WINDOWS set.
func TestWindowsInjectSequence(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_WINDOWS") == "" {
		t.Skip("set NSGO_REMOTE_WINDOWS to type into a window of this desktop")
	}
	var inj server.Injector
	var hid bool
	switch backend := os.Getenv("NSGO_REMOTE_INJECT"); backend {
	case "", "hid":
		dev, err := openHIDDevice()
		if err != nil {
			t.Skipf("the HID driver is out of reach: %v", err)
		}
		defer dev.close()
		inj, hid = &hidInjector{dev: dev}, true
	case "sendinput":
		w := &winInjector{}
		defer w.close()
		inj = w
	default:
		t.Fatalf("NSGO_REMOTE_INJECT=%s names no backend", backend)
	}
	t.Logf("injecting through %T", inj)

	cb, err := clipboard.New()
	if err != nil {
		t.Fatal(err)
	}
	saved := server.ClipboardContent{Text: "kept on the clipboard " + time.Now().Format(time.RFC3339Nano)}
	if err := cb.Write(saved); err != nil {
		t.Fatal(err)
	}

	const x, y, w, h = 200, 150, 700, 400
	e := newEdit(t, x, y, w, h)
	target := point{x + w/2, y + h/2}
	inj.Pointer(int(target.X), int(target.Y), 0)
	waitUntil(t, "the pointer to land", func() bool {
		var p point
		getCursorPos.Call(uintptr(unsafe.Pointer(&p)))
		return p == target
	})
	inj.Pointer(int(target.X), int(target.Y), server.ButtonLeft)
	inj.Pointer(int(target.X), int(target.Y), 0)

	inj.Key(KeyLeftShift, true)
	inj.Key(KeyH, true)
	inj.Key(KeyH, false)
	inj.Key(KeyLeftShift, false)
	for _, k := range []Usage{KeyI, KeySpace} {
		inj.Key(k, true)
		inj.Key(k, false)
	}
	inj.Text("世界 🙂 ünïcode")
	inj.Text("\n")
	inj.Text("second line")
	want := "Hi 世界 🙂 ünïcode\r\nsecond line"
	waitUntil(t, "the text", func() bool { return e.text() == want }, func() string { return e.text() })

	inj.Wheel(0, -120)
	inj.Wheel(0, 120)
	if d, ok := inj.(server.PointerDeltaInjector); ok {
		var before, after point
		getCursorPos.Call(uintptr(unsafe.Pointer(&before)))
		for range 10 {
			d.PointerDelta(2, 1, 0)
		}
		waitUntil(t, "the relative motion", func() bool {
			getCursorPos.Call(uintptr(unsafe.Pointer(&after)))
			return after.X > before.X && after.Y > before.Y
		})
	}
	if r, ok := inj.(server.ReleaseInjector); ok {
		r.ReleaseAll()
	}
	if got := e.text(); got != want {
		t.Errorf("the editor holds %q, want %q", got, want)
	}
	if hid {
		waitUntil(t, "the clipboard to get back its text", func() bool {
			_, ok := cb.ChangeCount()
			c, err := cb.Read()
			return ok && err == nil && c.Text == saved.Text
		})
	}
}

type point struct{ X, Y int32 }

// edit is a multiline edit control in a frame of its own, on a thread that
// pumps its messages.
type edit struct {
	hwnd   uintptr
	thread uintptr
	done   chan struct{}
}

func newEdit(t *testing.T, x, y, w, h int32) *edit {
	t.Helper()
	const (
		wsOverlappedWindow, wsVisible, wsChild = 0xCF0000, 0x10000000, 0x40000000
		esMultiline, esAutoVScroll             = 0x4, 0x40
		wmQuit                                 = 0x12
	)
	e := &edit{done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer close(e.done)
		e.thread, _, _ = getCurrentThreadID.Call()
		frame, err := createWindow("STATIC", wsOverlappedWindow|wsVisible, x-8, y-31, w+16, h+39, 0)
		if frame == 0 {
			ready <- err
			return
		}
		defer destroyWindow.Call(frame)
		e.hwnd, err = createWindow("EDIT", wsChild|wsVisible|esMultiline|esAutoVScroll, 0, 0, w, h, frame)
		if e.hwnd == 0 {
			ready <- err
			return
		}
		// Without an input method keys type the layout's characters.
		immAssociate.Call(e.hwnd, 0)
		setForeground.Call(frame)
		ready <- nil
		var msg [48]byte
		for {
			if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
				return
			}
			translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()
	if err := <-ready; err != nil {
		t.Fatalf("creating the edit window: %v", err)
	}
	t.Cleanup(func() {
		postThreadMessage.Call(e.thread, wmQuit, 0, 0)
		<-e.done
	})
	return e
}

func createWindow(class string, style uintptr, x, y, w, h int32, parent uintptr) (uintptr, error) {
	name, _ := syscall.UTF16PtrFromString(class)
	hwnd, _, err := createWindowEx.Call(0, uintptr(unsafe.Pointer(name)), 0, style,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, 0, 0, 0)
	return hwnd, err
}

func (e *edit) text() string {
	const wmGetText, wmGetTextLength = 0x0D, 0x0E
	n, _, _ := sendMessage.Call(e.hwnd, wmGetTextLength, 0, 0)
	buf := make([]uint16, n+1)
	sendMessage.Call(e.hwnd, wmGetText, n+1, uintptr(unsafe.Pointer(&buf[0])))
	return strings.TrimRight(syscall.UTF16ToString(buf), "\x00")
}

// waitUntil waits for ok, failing with what and, if given, what has
// turned out instead.
func waitUntil(t *testing.T, what string, ok func() bool, got ...func() string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			if len(got) > 0 {
				t.Fatalf("timed out waiting for %s; got %q", what, got[0]())
			}
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// fakeHID records the injector's writes, one collection's run each.
type fakeHID struct{ writes [][]byte }

func (f *fakeHID) submit(b []byte) error {
	f.writes = append(f.writes, append([]byte(nil), b...))
	return nil
}

func newTestHID() (*hidInjector, *fakeHID, *[]time.Duration) {
	dev := &fakeHID{}
	var slept []time.Duration
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	in := &hidInjector{
		dev:            dev,
		nowFn:          func() time.Time { return clock },
		sleepFn:        func(d time.Duration) { slept = append(slept, d); clock = clock.Add(d) },
		screenSizeFn:   func() (int, int) { return 1920, 1080 },
		cursorHiddenFn: func() bool { return false },
		pasteFn:        func(string, func()) error { return server.ErrClipboardUnavailable },
		keyOfFn:        func(rune) (Usage, Modifiers, bool) { return 0, 0, false },
		sendSASFn:      func() error { return nil },
	}
	return in, dev, &slept
}

// TestHIDInjectorPointer checks that a click places the absolute mouse and
// then presses on the relative one, after a gap, and that buttons carry
// over to deltas without a release.
func TestHIDInjectorPointer(t *testing.T) {
	in, dev, slept := newTestHID()
	in.Pointer(960, 540, server.ButtonRight)
	if len(dev.writes) != 2 || dev.writes[0][0] != reportAbsolute || dev.writes[1][0] != reportRelative {
		t.Fatalf("writes % x", dev.writes)
	}
	if abs := dev.writes[0]; abs[1] != 0 || int(abs[2])|int(abs[3])<<8 != hidAbsolute(960, 1920) {
		t.Errorf("absolute report % x", abs)
	}
	if rel := dev.writes[1]; rel[1] != byte(server.ButtonRight) || rel[2] != 0 || rel[4] != 0 {
		t.Errorf("press % x", rel)
	}
	if len(*slept) != 1 || (*slept)[0] != collectionGap {
		t.Errorf("slept %v between the collections, want %v", *slept, collectionGap)
	}

	dev.writes = nil
	in.PointerDelta(5, -3, server.ButtonRight)
	in.PointerDelta(0, 0, 0)
	if len(dev.writes) != 2 {
		t.Fatalf("writes % x", dev.writes)
	}
	if d := dev.writes[0]; d[0] != reportRelative || d[1] != byte(server.ButtonRight) || int8(d[2]) != 5 || int8(d[4]) != -3 {
		t.Errorf("delta % x, want a move holding the right button", d)
	}
	if r := dev.writes[1]; r[1] != 0 {
		t.Errorf("release % x", r)
	}

	// A move with the buttons as they are never touches the relative mouse.
	dev.writes = nil
	in.Pointer(10, 10, 0)
	if len(dev.writes) != 1 || dev.writes[0][0] != reportAbsolute {
		t.Errorf("writes % x", dev.writes)
	}
}

// TestHIDInjectorText checks that text is pasted with Ctrl+V and line
// breaks pressed, or typed by the layout's keys where pasting fails.
func TestHIDInjectorText(t *testing.T) {
	in, dev, _ := newTestHID()
	in.Key(KeyLeftShift, true)
	dev.writes = nil
	var pasted []string
	in.pasteFn = func(text string, keys func()) error {
		pasted = append(pasted, text)
		keys()
		return nil
	}
	in.Text("世界\nok")
	if !slices.Equal(pasted, []string{"世界", "ok"}) {
		t.Errorf("pasted %q", pasted)
	}
	// Each paste and the Enter is four keyboard reports: the chord's
	// modifiers, the key down and up, then the held modifiers back.
	var reports [][]byte
	for _, w := range dev.writes {
		for i := 0; i < len(w); i += keyboardReportSize {
			reports = append(reports, w[i:i+keyboardReportSize])
		}
	}
	if len(reports) != 12 {
		t.Fatalf("%d keyboard reports", len(reports))
	}
	vBit := func(r []byte) bool { i := KeyV - keyBitmapFirst; return r[2+i/8]&(1<<(i%8)) != 0 }
	if r := reports[1]; r[1] != byte(modBit(KeyLeftCtrl)) || !vBit(r) {
		t.Errorf("paste report % x, want Ctrl alone with V", r)
	}
	if r := reports[3]; r[1] != byte(modBit(KeyLeftShift)) || vBit(r) {
		t.Errorf("after the paste % x, want Shift held again", r)
	}
	enter := reports[5]
	if i := KeyEnter - keyBitmapFirst; enter[2+i/8]&(1<<(i%8)) == 0 || enter[1] != byte(modBit(KeyLeftShift)) {
		t.Errorf("Enter report % x", enter)
	}

	// Away from the clipboard the layout types what it has keys for.
	dev.writes = nil
	in.Key(KeyLeftShift, false)
	dev.writes = nil
	in.pasteFn = func(string, func()) error { return server.ErrClipboardUnavailable }
	in.keyOfFn = func(r rune) (Usage, Modifiers, bool) {
		if r == 'A' {
			return KeyA, modBit(KeyLeftShift), true
		}
		return 0, 0, false
	}
	in.Text("A世")
	if len(dev.writes) != 1 || len(dev.writes[0]) != 4*keyboardReportSize {
		t.Fatalf("writes % x", dev.writes)
	}
	if r := dev.writes[0][keyboardReportSize:]; r[1] != byte(modBit(KeyLeftShift)) || r[2]&1 == 0 {
		t.Errorf("Shift+A report % x", r[:keyboardReportSize])
	}
}

// TestHIDInjectorRelease checks that ReleaseAll lets go of the buttons and
// keys at once, and that a refused SAS presses Ctrl+Alt+Del.
func TestHIDInjectorRelease(t *testing.T) {
	in, dev, _ := newTestHID()
	in.ReleaseAll()
	if len(dev.writes) != 0 {
		t.Fatalf("releasing nothing wrote % x", dev.writes)
	}
	in.Key(KeyLeftCtrl, true)
	in.Key(KeyA, true)
	in.PointerDelta(0, 0, server.ButtonLeft)
	dev.writes = nil
	in.ReleaseAll()
	if len(dev.writes) != 2 || dev.writes[0][1] != 0 || !bytes.Equal(dev.writes[1], (&hidKeyboard{}).report(nil)) {
		t.Errorf("release writes % x", dev.writes)
	}

	dev.writes = nil
	in.sendSASFn = func() error { return syscall.ERROR_ACCESS_DENIED }
	in.SendSAS()
	if len(dev.writes) != 1 || len(dev.writes[0]) != 4*keyboardReportSize {
		t.Fatalf("SAS writes % x", dev.writes)
	}
	r := dev.writes[0][keyboardReportSize : 2*keyboardReportSize]
	del := KeyDelete - keyBitmapFirst
	if r[1] != byte(modBit(KeyLeftCtrl)|modBit(KeyLeftAlt)) || r[2+del/8]&(1<<(del%8)) == 0 {
		t.Errorf("Ctrl+Alt+Del report % x", r)
	}
}
