package capture

import (
	"context"
	"errors"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/windows"
)

var (
	createWindowEx     = windows.User32.NewProc("CreateWindowExW")
	destroyWindow      = windows.User32.NewProc("DestroyWindow")
	setExecState       = windows.Kernel32.NewProc("SetThreadExecutionState")
	getCurrentThreadID = windows.Kernel32.NewProc("GetCurrentThreadId")
)

type mockDup struct {
	frames func() (*Frame, error)
	closed atomic.Int32
}

func (m *mockDup) frame(*sync.Mutex) (*Frame, error) { return m.frames() }
func (m *mockDup) close()                            { m.closed.Add(1) }

func fakeNV12Frame(w, h int) *Frame {
	return NewFrame(codec.Frame{
		Format: codec.NV12, Width: w, Height: h,
		Data: make([]byte, w*h), Stride: w,
		UV: make([]byte, w*h/2), UVStride: w,
	}, time.Now(), nil)
}

func fakeBGRAFrame(w, h int) *Frame {
	return NewFrame(codec.Frame{
		Format: codec.BGRA, Width: w, Height: h,
		Data: make([]byte, w*h*4), Stride: w * 4,
	}, time.Now(), nil)
}

func currentTID() uintptr {
	r, _, _ := getCurrentThreadID.Call()
	return r
}

func TestWinCapturerDesktopFollowAndGDIFallback(t *testing.T) {
	var (
		mu          sync.Mutex
		now         = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		desktop     = "Default"
		attached    = "Default"
		dupMode     = "ok" // "ok", "access_denied", "unsupported", "not_available"
		wakeCalls   int
		dupOpens    int
		gdiCalls    int
		tids        = map[uintptr]bool{}
		activeDup   *mockDup
		frameResult func() (*Frame, error)
	)
	recordTID := func() {
		tids[currentTID()] = true
	}

	c := &winCapturer{
		minInterval:    time.Millisecond,
		gdiInterval:    time.Millisecond,
		retryDelay:     time.Millisecond,
		deskCheckDelay: 100 * time.Millisecond,
		dxgiRetryDelay: 300 * time.Millisecond,
		nowFn: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		wakeDisplayFn: func() {
			mu.Lock()
			defer mu.Unlock()
			recordTID()
			wakeCalls++
		},
		attachDesktopFn: func() (string, bool, error) {
			mu.Lock()
			defer mu.Unlock()
			recordTID()
			if attached != desktop {
				attached = desktop
				return desktop, true, nil
			}
			return desktop, false, nil
		},
		duplicateFn: func() (frameSource, error) {
			mu.Lock()
			defer mu.Unlock()
			recordTID()
			dupOpens++
			switch dupMode {
			case "access_denied":
				return nil, errAccessDenied
			case "unsupported":
				return nil, errUnsupported
			case "not_available":
				return nil, errNotAvailable
			}
			d := &mockDup{frames: func() (*Frame, error) {
				mu.Lock()
				fn := frameResult
				recordTID()
				mu.Unlock()
				return fn()
			}}
			activeDup = d
			return d, nil
		},
		screenSizeFn: func() (int, int) {
			mu.Lock()
			defer mu.Unlock()
			recordTID()
			return 1920, 1080
		},
		gdiFrameFn: func(w, h int) (*Frame, error) {
			mu.Lock()
			defer mu.Unlock()
			recordTID()
			gdiCalls++
			return fakeBGRAFrame(w, h), nil
		},
	}

	frameResult = func() (*Frame, error) { return fakeNV12Frame(1920, 1080), nil }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Start on Default: wakes display, opens DXGI, returns NV12.
	f, err := c.Next(ctx)
	if err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if cf := f.(*Frame); cf.Format != codec.NV12 {
		t.Fatalf("first frame format = %v, want NV12", cf.Format)
	}
	if wakeCalls != 1 {
		t.Errorf("wakeCalls = %d, want 1", wakeCalls)
	}
	firstDup := activeDup

	// 2. Desktop switches to Winlogon during a DXGI access-lost error, and
	//    DuplicateOutput fails with E_ACCESSDENIED -> falls back to GDI BGRA.
	mu.Lock()
	desktop = "Winlogon"
	dupMode = "access_denied"
	frameResult = func() (*Frame, error) { return nil, errAccessLost }
	now = now.Add(time.Second)
	mu.Unlock()

	f, err = c.Next(ctx)
	if err != nil {
		t.Fatalf("Winlogon fallback Next: %v", err)
	}
	if cf := f.(*Frame); cf.Format != codec.BGRA {
		t.Fatalf("fallback frame format = %v, want BGRA", cf.Format)
	}
	if firstDup.closed.Load() != 1 {
		t.Errorf("first duplication closed %d times, want 1", firstDup.closed.Load())
	}
	if !c.gdiFallback {
		t.Error("expected gdiFallback == true on Winlogon")
	}

	// 3. While still on Winlogon before dxgiRetryDelay, serves GDI without retrying DXGI.
	opensBefore := dupOpens
	mu.Lock()
	now = now.Add(50 * time.Millisecond)
	mu.Unlock()
	f, err = c.Next(ctx)
	if err != nil {
		t.Fatalf("second GDI frame: %v", err)
	}
	if cf := f.(*Frame); cf.Format != codec.BGRA {
		t.Fatalf("second GDI frame format = %v, want BGRA", cf.Format)
	}
	if dupOpens != opensBefore {
		t.Errorf("DXGI retried early: opens %d -> %d", opensBefore, dupOpens)
	}

	// 4. After dxgiRetryDelay, retries DXGI (still failing with DXGI_ERROR_UNSUPPORTED)
	//    and continues serving GDI frames.
	mu.Lock()
	dupMode = "unsupported"
	now = now.Add(400 * time.Millisecond)
	mu.Unlock()
	f, err = c.Next(ctx)
	if err != nil {
		t.Fatalf("GDI frame after DXGI retry: %v", err)
	}
	if cf := f.(*Frame); cf.Format != codec.BGRA {
		t.Fatalf("frame format = %v, want BGRA", cf.Format)
	}
	if dupOpens <= opensBefore {
		t.Errorf("expected periodic DXGI retry, opens stayed %d", dupOpens)
	}

	// 5. Switch back to Default: desktop change triggers immediate DXGI recovery.
	mu.Lock()
	desktop = "Default"
	dupMode = "ok"
	frameResult = func() (*Frame, error) { return fakeNV12Frame(1920, 1080), nil }
	now = now.Add(200 * time.Millisecond) // >= deskCheckDelay (100ms), < dxgiRetryDelay (300ms)
	mu.Unlock()

	f, err = c.Next(ctx)
	if err != nil {
		t.Fatalf("recovery Next: %v", err)
	}
	if cf := f.(*Frame); cf.Format != codec.NV12 {
		t.Fatalf("recovered frame format = %v, want NV12", cf.Format)
	}
	if c.gdiFallback {
		t.Error("expected gdiFallback == false after DXGI recovery")
	}
	recoveredDup := activeDup

	// 6. Timeout followed by desktop switch to Screen-saver recreates duplication.
	var timedOut atomic.Bool
	mu.Lock()
	desktop = "Screen-saver"
	frameResult = func() (*Frame, error) {
		if timedOut.CompareAndSwap(false, true) {
			mu.Lock()
			now = now.Add(200 * time.Millisecond)
			mu.Unlock()
			return nil, errWaitTimeout
		}
		return fakeNV12Frame(1920, 1080), nil
	}
	now = now.Add(200 * time.Millisecond)
	mu.Unlock()

	f, err = c.Next(ctx)
	if err != nil {
		t.Fatalf("timeout desktop switch Next: %v", err)
	}
	if recoveredDup.closed.Load() != 1 {
		t.Errorf("recovered duplication not closed on timeout desktop switch")
	}
	if activeDup == recoveredDup {
		t.Error("expected new duplication after desktop switch on timeout")
	}
	if len(tids) != 1 {
		t.Errorf("capture calls ran on %d OS threads, want 1 dedicated thread", len(tids))
	}

	// 7. Cancel context and verify clean worker/duplication teardown.
	lastDup := activeDup
	cancel()
	if _, err := c.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next after cancel: %v, want context.Canceled", err)
	}
	if lastDup.closed.Load() != 1 {
		t.Errorf("last duplication closed %d times on stop, want 1", lastDup.closed.Load())
	}
	if c.worker != nil {
		t.Error("worker was not cleaned up on stop")
	}
}

func TestWinCapturerNonSystemAccessDeniedRecovers(t *testing.T) {
	var (
		mu       sync.Mutex
		locked   = true
		attempts int
	)
	c := &winCapturer{
		minInterval:    time.Millisecond,
		gdiInterval:    time.Millisecond,
		retryDelay:     time.Millisecond,
		deskCheckDelay: time.Millisecond,
		dxgiRetryDelay: time.Millisecond,
		wakeDisplayFn:  func() {},
		attachDesktopFn: func() (string, bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if locked {
				return "", false, syscall.Errno(5) // ERROR_ACCESS_DENIED
			}
			return "Default", true, nil
		},
		duplicateFn: func() (frameSource, error) {
			mu.Lock()
			defer mu.Unlock()
			attempts++
			if locked {
				if attempts >= 3 {
					locked = false
				}
				return nil, errAccessDenied
			}
			return &mockDup{frames: func() (*Frame, error) { return fakeNV12Frame(640, 480), nil }}, nil
		},
		screenSizeFn: func() (int, int) { return 640, 480 },
		gdiFrameFn: func(int, int) (*Frame, error) {
			return nil, syscall.Errno(5)
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	f, err := c.Next(ctx)
	if err != nil {
		t.Fatalf("Next while non-SYSTEM locked then unlocked: %v", err)
	}
	if cf := f.(*Frame); cf.Format != codec.NV12 {
		t.Fatalf("recovered frame = %v, want NV12", cf.Format)
	}
	cancel()
	_, _ = c.Next(ctx)
}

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
