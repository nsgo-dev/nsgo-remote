package capture

import (
	"context"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/windows"
)

var (
	createWindowEx = windows.User32.NewProc("CreateWindowExW")
	destroyWindow  = windows.User32.NewProc("DestroyWindow")
	setExecState   = windows.Kernel32.NewProc("SetThreadExecutionState")
)

// flash shows a window for a moment, so the desktop changes.
func flash(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class, _ := syscall.UTF16PtrFromString("STATIC")
	const wsPopup, wsVisible, wsExTopmost, wsExNoActivate = 0x80000000, 0x10000000, 0x8, 0x8000000
	hwnd, _, err := createWindowEx.Call(wsExTopmost|wsExNoActivate, uintptr(unsafe.Pointer(class)), 0,
		wsPopup|wsVisible, 100, 100, 200, 200, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Errorf("CreateWindowEx: %v", err)
		return
	}
	time.Sleep(100 * time.Millisecond)
	destroyWindow.Call(hwnd)
}

func TestWindowsCapture(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_WINDOWS") == "" {
		t.Skip("set NSGO_REMOTE_WINDOWS=1 to capture this PC's display")
	}
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	sw, sh := windows.ScreenSize()
	// Duplication sends nothing while the display sleeps.
	setExecState.Call(2) // ES_DISPLAY_REQUIRED
	time.Sleep(time.Second)
	for session := range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		// The first frame comes at once, the desktop as it is; the next
		// once it changes, in NV12.
		for i := range 2 {
			start := time.Now()
			if i == 1 {
				go flash(t)
			}
			f, err := c.Next(ctx)
			if err != nil {
				cancel()
				t.Fatalf("session %d frame %d: Next: %v", session, i, err)
			}
			cf := f.(*Frame)
			w, h := cf.Size()
			format, stride := cf.Format, cf.Stride
			cf.Done()
			if w != sw&^1 || h != sh&^1 {
				t.Fatalf("session %d frame %d: captured %dx%d, want %dx%d", session, i, w, h, sw&^1, sh&^1)
			}
			if i == 1 && format != codec.NV12 {
				t.Errorf("session %d frame %d: captured %v, want NV12", session, i, format)
			}
			t.Logf("session %d frame %d: %dx%d %v, stride %d, in %v", session, i, w, h, format, stride, time.Since(start).Round(time.Millisecond))
		}
		cancel()
		if _, err := c.Next(ctx); err == nil {
			t.Fatalf("session %d: Next after the context ended returned no error", session)
		}
	}
}
