package cursor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/windows"
	"github.com/nsgo-dev/nsgo-remote/server"
)

func TestColorToRGBA(t *testing.T) {
	mask := []byte{0, 0, 0, 0, 255, 255, 255, 255}
	// Pixels with alpha keep it, whatever the mask.
	got := colorToRGBA([]byte{1, 2, 3, 128, 4, 5, 6, 0}, mask)
	if want := []byte{3, 2, 1, 128, 6, 5, 4, 0}; !bytes.Equal(got, want) {
		t.Errorf("with alpha: %v, want %v", got, want)
	}
	// Pixels without alpha take it from the mask.
	got = colorToRGBA([]byte{1, 2, 3, 0, 4, 5, 6, 0}, mask)
	if want := []byte{3, 2, 1, 255, 6, 5, 4, 0}; !bytes.Equal(got, want) {
		t.Errorf("from the mask: %v, want %v", got, want)
	}
}

func TestMonoToRGBA(t *testing.T) {
	black, white := []byte{0, 0, 0, 0}, []byte{255, 255, 255, 255}
	join := func(px ...[]byte) []byte { return bytes.Join(px, nil) }

	// All four AND/XOR pixel kinds in a 4x1 strip; XOR-invert is next to white (not transparent).
	got := monoToRGBA(join(white, black, black, white), join(black, black, white, white), 4, 1)
	want := join([]byte{0, 0, 0, 0}, []byte{0, 0, 0, 255}, []byte{255, 255, 255, 255}, []byte{0, 0, 0, 255})
	if !bytes.Equal(got, want) {
		t.Errorf("monoToRGBA 4x1 = %v, want %v", got, want)
	}

	// Single XOR-invert pixel in center of a 3x3 transparent grid gets a 1px white outline.
	and3 := make([]byte, 3*3*4)
	xor3 := make([]byte, 3*3*4)
	for i := 0; i < len(and3); i += 4 {
		copy(and3[i:i+4], white) // transparent (a=1, x=0)
	}
	center := (1*3 + 1) * 4
	copy(xor3[center:center+4], white) // center is XOR-invert (a=1, x=1)

	got3 := monoToRGBA(and3, xor3, 3, 3)
	for y := range 3 {
		for x := range 3 {
			i := (y*3 + x) * 4
			px := got3[i : i+4]
			if x == 1 && y == 1 {
				if !bytes.Equal(px, []byte{0, 0, 0, 255}) {
					t.Errorf("center (%d,%d) = %v, want opaque black", x, y, px)
				}
			} else if !bytes.Equal(px, []byte{255, 255, 255, 255}) {
				t.Errorf("outline (%d,%d) = %v, want opaque white", x, y, px)
			}
		}
	}

	// 1px outline does not bleed past distance 1 and preserves existing opaque black pixels.
	and5 := make([]byte, 5*5*4)
	xor5 := make([]byte, 5*5*4)
	for i := 0; i < len(and5); i += 4 {
		copy(and5[i:i+4], white)
	}
	// Put an opaque black pixel (!a && !x) at (1, 2) and XOR-invert (a && x) at (2, 2).
	copy(and5[(2*5+1)*4:], black)
	copy(xor5[(2*5+2)*4:], white)
	got5 := monoToRGBA(and5, xor5, 5, 5)
	if px := got5[(2*5+1)*4 : (2*5+1)*4+4]; !bytes.Equal(px, []byte{0, 0, 0, 255}) {
		t.Errorf("existing opaque black at (1,2) = %v, want opaque black", px)
	}
	if px := got5[(2*5+3)*4 : (2*5+3)*4+4]; !bytes.Equal(px, []byte{255, 255, 255, 255}) {
		t.Errorf("adjacent transparent at (3,2) = %v, want white outline", px)
	}
	if px := got5[(2*5+4)*4 : (2*5+4)*4+4]; !bytes.Equal(px, []byte{0, 0, 0, 0}) {
		t.Errorf("distance-2 pixel at (4,2) = %v, want transparent", px)
	}
}

func TestWinCursorSample(t *testing.T) {
	arrow := uintptr(100)
	ibeam := uintptr(200)
	arrowShape := &server.CursorShape{Width: 1, Height: 1, Pixels: []byte{255, 255, 255, 255}}
	ibeamShape := &server.CursorShape{Width: 1, Height: 1, Pixels: []byte{0, 0, 0, 255}}

	// Issue #47: after touch or pen input, Windows reports the cursor as
	// CURSOR_SUPPRESSED with no handle. Read as hidden and shapeless, a
	// session starting then sent neither a shape nor a visible cursor,
	// even once the injected pointer showed it again.
	t.Run("session_starts_with_touch_suppressed_cursor", func(t *testing.T) {
		info := cursorInfo{flags: cursorSuppressed, x: 1050, y: 550}
		cur := &winCursor{
			screenSizeFn:    func() (int, int) { return 1280, 800 },
			loadArrowFn:     func() uintptr { return arrow },
			attachDesktopFn: func() (string, bool, error) { return "Default", false, nil },
			readShapeFn: func(h uintptr) *server.CursorShape {
				if h == arrow {
					return arrowShape
				}
				return nil
			},
			cursorInfoFn: func() (cursorInfo, bool) { return info, true },
		}
		ctx, cancel := context.WithCancel(context.Background())
		if st, err := cur.Next(ctx); err != nil || !st.Visible || st.X != 1050 || st.Y != 550 || st.Shape != arrowShape {
			t.Fatalf("first Next = (%+v, %v), want a visible arrow at (1050,550)", st, err)
		}
		// The injected move shows the cursor at the client's pointer.
		info = cursorInfo{flags: cursorShowing, cursor: arrow, x: 260, y: 260}
		if st, err := cur.Next(ctx); err != nil || !st.Visible || st.X != 260 || st.Y != 260 || st.Shape != nil {
			t.Fatalf("Next after the move = (%+v, %v), want visible at (260,260) with no new shape", st, err)
		}
		cancel()
		if _, err := cur.Next(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Next after the session = %v, want context.Canceled", err)
		}
		// The next session gets the still cursor's shape and position at once.
		ctx, cancel = context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if st, err := cur.Next(ctx); err != nil || !st.Visible || st.X != 260 || st.Y != 260 || st.Shape != arrowShape {
			t.Fatalf("first Next of the next session = (%+v, %v), want a visible arrow at (260,260)", st, err)
		}
		cancel()
		cur.Next(ctx)
	})

	// A game hiding the cursor with SetCursor(NULL), as in WM_SETCURSOR
	// while it turns the camera, clears CURSOR_SHOWING too on Windows 11, so
	// the client sees it hidden and moves by deltas.
	t.Run("set_cursor_null_is_hidden", func(t *testing.T) {
		info := cursorInfo{flags: cursorShowing, cursor: arrow, x: 50, y: 60}
		cur := &winCursor{
			screenSizeFn: func() (int, int) { return 1920, 1080 },
			loadArrowFn:  func() uintptr { return arrow },
			readShapeFn:  func(uintptr) *server.CursorShape { return arrowShape },
			cursorInfoFn: func() (cursorInfo, bool) { return info, true },
		}
		if st, ok := cur.sample(); !ok || !st.Visible {
			t.Fatalf("sample = (%+v, %v), want a visible arrow", st, ok)
		}
		info = cursorInfo{x: 50, y: 60}
		if st, ok := cur.sample(); !ok || st.Visible {
			t.Fatalf("sample = (%+v, %v), want the cursor hidden", st, ok)
		}
	})

	t.Run("first_send_readShape_failure_falls_back_and_retries", func(t *testing.T) {
		allowIbeam := false
		cur := &winCursor{
			screenSizeFn: func() (int, int) { return 1920, 1080 },
			loadArrowFn:  func() uintptr { return arrow },
			readShapeFn: func(h uintptr) *server.CursorShape {
				if h == arrow {
					return arrowShape
				}
				if h == ibeam && allowIbeam {
					return ibeamShape
				}
				return nil
			},
			cursorInfoFn: func() (cursorInfo, bool) {
				return cursorInfo{flags: cursorShowing, cursor: ibeam, x: 10, y: 20}, true
			},
		}
		// First send: ibeam read fails -> falls back to arrow, handle records arrow so ibeam is retried.
		st, ok := cur.sample()
		if !ok || !st.Visible || st.Shape != arrowShape {
			t.Fatalf("first sample = (%+v, %v), want fallback arrowShape", st, ok)
		}
		if cur.handle != arrow {
			t.Fatalf("handle = %d, want %d", cur.handle, arrow)
		}
		// Still failing and position unchanged -> no redundant update.
		if _, ok := cur.sample(); ok {
			t.Fatal("expected no update while shape read keeps failing at same position")
		}
		// Transient failure clears -> ibeam shape is retried and sent.
		allowIbeam = true
		st, ok = cur.sample()
		if !ok || st.Shape != ibeamShape {
			t.Fatalf("retry sample = (%+v, %v), want ibeamShape", st, ok)
		}
		if cur.handle != ibeam {
			t.Fatalf("handle = %d, want %d", cur.handle, ibeam)
		}
	})

	t.Run("later_readShape_failure_keeps_previous_handle", func(t *testing.T) {
		curHandle := arrow
		allowIbeam := false
		cur := &winCursor{
			screenSizeFn: func() (int, int) { return 1920, 1080 },
			loadArrowFn:  func() uintptr { return arrow },
			readShapeFn: func(h uintptr) *server.CursorShape {
				if h == arrow {
					return arrowShape
				}
				if h == ibeam && allowIbeam {
					return ibeamShape
				}
				return nil
			},
			cursorInfoFn: func() (cursorInfo, bool) {
				return cursorInfo{flags: cursorShowing, cursor: curHandle, x: 10, y: 20}, true
			},
		}
		if st, ok := cur.sample(); !ok || st.Shape != arrowShape {
			t.Fatalf("initial sample = (%+v, %v), want arrowShape", st, ok)
		}
		curHandle = ibeam
		if _, ok := cur.sample(); ok {
			t.Fatal("expected no update when later shape read fails at same position")
		}
		if cur.handle != arrow {
			t.Fatalf("handle updated to %d on nil readShape, want %d", cur.handle, arrow)
		}
		allowIbeam = true
		if st, ok := cur.sample(); !ok || st.Shape != ibeamShape {
			t.Fatalf("retry sample = (%+v, %v), want ibeamShape", st, ok)
		}
	})

	t.Run("reattaches_when_GetCursorInfo_fails_on_Winlogon", func(t *testing.T) {
		attached := false
		attachCalls := 0
		cur := &winCursor{
			screenSizeFn: func() (int, int) { return 1920, 1080 },
			loadArrowFn:  func() uintptr { return arrow },
			readShapeFn: func(h uintptr) *server.CursorShape {
				if h == arrow {
					return arrowShape
				}
				return nil
			},
			attachDesktopFn: func() (string, bool, error) {
				attachCalls++
				if !attached {
					attached = true
					return "Winlogon", true, nil
				}
				return "Winlogon", false, nil
			},
			cursorInfoFn: func() (cursorInfo, bool) {
				if !attached {
					return cursorInfo{}, false
				}
				return cursorInfo{flags: cursorShowing, cursor: arrow, x: 300, y: 400}, true
			},
		}
		st, ok := cur.sample()
		if !ok || !st.Visible || st.X != 300 || st.Y != 400 || st.Shape != arrowShape {
			t.Fatalf("sample after Winlogon attach = (%+v, %v), want visible arrow at (300,400)", st, ok)
		}
		if attachCalls != 1 {
			t.Errorf("attachCalls = %d, want 1", attachCalls)
		}
	})

	t.Run("next_runs_on_locked_thread_and_cleans_up", func(t *testing.T) {
		getCurrentTID := windows.Kernel32.NewProc("GetCurrentThreadId")
		var (
			mu   sync.Mutex
			tids = map[uintptr]bool{}
			pos  int32
		)
		recordTID := func() {
			r, _, _ := getCurrentTID.Call()
			mu.Lock()
			tids[r] = true
			mu.Unlock()
		}
		cur := &winCursor{
			screenSizeFn: func() (int, int) { recordTID(); return 1920, 1080 },
			loadArrowFn:  func() uintptr { recordTID(); return arrow },
			readShapeFn:  func(uintptr) *server.CursorShape { recordTID(); return arrowShape },
			attachDesktopFn: func() (string, bool, error) {
				recordTID()
				return "Default", false, nil
			},
			cursorInfoFn: func() (cursorInfo, bool) {
				recordTID()
				pos += 10
				return cursorInfo{flags: cursorShowing, cursor: arrow, x: pos, y: 20}, true
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		st1, err := cur.Next(ctx)
		if err != nil || !st1.Visible || st1.X != 10 {
			t.Fatalf("first Next = (%+v, %v), want visible at x=10", st1, err)
		}
		st2, err := cur.Next(ctx)
		if err != nil || !st2.Visible || st2.X != 20 {
			t.Fatalf("second Next = (%+v, %v), want visible at x=20", st2, err)
		}
		cancel()
		if _, err := cur.Next(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Next after cancel = %v, want context.Canceled", err)
		}
		if cur.worker != nil {
			t.Error("cursor worker was not stopped on context cancel")
		}
		if len(tids) != 1 {
			t.Errorf("cursor polling ran on %d OS threads, want 1 dedicated thread", len(tids))
		}
	})
}

func TestWindowsCursor(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_WINDOWS") == "" {
		t.Skip("set NSGO_REMOTE_WINDOWS=1 to read this PC's cursor")
	}
	cur, err := New()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st, err := cur.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Shape == nil || len(st.Shape.Pixels) != st.Shape.Width*st.Shape.Height*4 {
		t.Fatalf("the first state has no shape: %+v", st)
	}
	opaque := 0
	for i := 3; i < len(st.Shape.Pixels); i += 4 {
		if st.Shape.Pixels[i] != 0 {
			opaque++
		}
	}
	if opaque == 0 {
		t.Error("the cursor's shape is all transparent")
	}
	t.Logf("cursor at (%d,%d) visible %v, %dx%d hot (%d,%d), %d pixels shown",
		st.X, st.Y, st.Visible, st.Shape.Width, st.Shape.Height, st.Shape.HotX, st.Shape.HotY, opaque)
}
