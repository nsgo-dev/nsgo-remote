//go:build windows

// Package windows reaches the Win32 functions the Windows backends share
// through syscall, in a process aware of each monitor's DPI so it sees
// physical pixels.
package windows

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	User32   = syscall.NewLazyDLL("user32.dll")
	Kernel32 = syscall.NewLazyDLL("kernel32.dll")
	Shcore   = syscall.NewLazyDLL("shcore.dll")
	sas      = syscall.NewLazyDLL("sas.dll")

	setDpiAwarenessContext   = User32.NewProc("SetProcessDpiAwarenessContext")
	getSystemMetrics         = User32.NewProc("GetSystemMetrics")
	openInputDesktop         = User32.NewProc("OpenInputDesktop")
	getThreadDesktop         = User32.NewProc("GetThreadDesktop")
	setThreadDesktop         = User32.NewProc("SetThreadDesktop")
	closeDesktop             = User32.NewProc("CloseDesktop")
	getUserObjectInformation = User32.NewProc("GetUserObjectInformationW")

	processIdToSessionId    = Kernel32.NewProc("ProcessIdToSessionId")
	getCurrentThreadId      = Kernel32.NewProc("GetCurrentThreadId")
	setThreadExecutionState = Kernel32.NewProc("SetThreadExecutionState")

	sendSAS = sas.NewProc("SendSAS")

	awareOnce sync.Once
)

const (
	// perMonitorAwareV2 is DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2.
	perMonitorAwareV2 = ^uintptr(3) // -4

	uoiName        = 2          // UOI_NAME
	maximumAllowed = 0x02000000 // MAXIMUM_ALLOWED

	// desktopFallbackAccess is used if OpenInputDesktop rejects MAXIMUM_ALLOWED.
	desktopReadObjects    = 0x0001
	desktopWriteObjects   = 0x0080
	desktopSwitchDesktop  = 0x0100
	genericRead           = 0x80000000
	desktopFallbackAccess = desktopReadObjects | desktopWriteObjects | desktopSwitchDesktop | genericRead

	esSystemRequired  = 0x00000001 // ES_SYSTEM_REQUIRED
	esDisplayRequired = 0x00000002 // ES_DISPLAY_REQUIRED
)

// Load makes the process aware of each monitor's DPI, so Windows neither
// scales the coordinates it reports nor the ones it takes, and checks that
// the process runs in a user's session, the only ones with a desktop to
// inject into and display modes to set.
func Load() error {
	if err := User32.Load(); err != nil {
		return err
	}
	awareOnce.Do(func() {
		// It fails only when the awareness is already set, as by a manifest.
		setDpiAwarenessContext.Call(perMonitorAwareV2)
	})
	var session uint32
	if r, _, err := processIdToSessionId.Call(uintptr(syscall.Getpid()), uintptr(unsafe.Pointer(&session))); r == 0 {
		return err
	}
	if session == 0 {
		return ErrNoDesktop
	}
	return nil
}

// ErrNoDesktop reports a server in session 0, where services and SSH run
// without the signed-in user's desktop.
var ErrNoDesktop = errors.New("windows: the server runs in session 0, which has no desktop to inject into or display to change; " +
	"run it in the signed-in user's session, such as from a terminal on the desktop or a scheduled task that runs only when the user is logged on")

// ScreenSize returns the primary monitor's size in physical pixels.
func ScreenSize() (width, height int) {
	w, _, _ := getSystemMetrics.Call(0) // SM_CXSCREEN
	h, _, _ := getSystemMetrics.Call(1) // SM_CYSCREEN
	return int(int32(w)), int(int32(h))
}

// VirtualScreen returns the bounds of every monitor together on the desktop,
// in physical pixels.
func VirtualScreen() (x, y, width, height int) {
	vx, _, _ := getSystemMetrics.Call(76) // SM_XVIRTUALSCREEN
	vy, _, _ := getSystemMetrics.Call(77) // SM_YVIRTUALSCREEN
	w, _, _ := getSystemMetrics.Call(78)  // SM_CXVIRTUALSCREEN
	h, _, _ := getSystemMetrics.Call(79)  // SM_CYVIRTUALSCREEN
	return int(int32(vx)), int(int32(vy)), int(int32(w)), int(int32(h))
}

// CurrentThreadDesktop returns the calling OS thread's desktop handle, which
// must not be closed by the caller.
func CurrentThreadDesktop() uintptr {
	tid, _, _ := getCurrentThreadId.Call()
	h, _, _ := getThreadDesktop.Call(tid)
	return h
}

// RestoreThreadDesktop switches the calling OS thread back to initDesk and
// closes the previous handle if AttachInputDesktop had replaced it.
func RestoreThreadDesktop(initDesk uintptr) {
	cur := CurrentThreadDesktop()
	if cur == 0 || cur == initDesk || initDesk == 0 {
		return
	}
	if r, _, _ := setThreadDesktop.Call(initDesk); r != 0 {
		closeDesktop.Call(cur)
	}
}

// desktopName reads a desktop handle's name through GetUserObjectInformationW.
func desktopName(h uintptr) (string, error) {
	if h == 0 {
		return "", errors.New("windows: null desktop handle")
	}
	var buf [256]uint16
	var needed uint32
	r, _, err := getUserObjectInformation.Call(
		h,
		uoiName,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)*2),
		uintptr(unsafe.Pointer(&needed)),
	)
	if r != 0 {
		return syscall.UTF16ToString(buf[:]), nil
	}
	const errInsufficientBuffer = syscall.Errno(122)
	if err == errInsufficientBuffer && needed > 0 {
		big := make([]uint16, (needed+1)/2)
		r, _, err = getUserObjectInformation.Call(
			h,
			uoiName,
			uintptr(unsafe.Pointer(&big[0])),
			uintptr(len(big)*2),
			uintptr(unsafe.Pointer(&needed)),
		)
		if r != 0 {
			return syscall.UTF16ToString(big), nil
		}
	}
	return "", err
}

type desktopOps struct {
	openInput func() (uintptr, error)
	current   func() uintptr
	name      func(uintptr) (string, error)
	set       func(uintptr) error
	close     func(uintptr)
}

func attachInputDesktop(ops desktopOps) (name string, changed bool, err error) {
	inputDesk, openErr := ops.openInput()
	if inputDesk == 0 {
		return "", false, openErr
	}
	inputName, _ := ops.name(inputDesk)

	curDesk := ops.current()
	var curName string
	if curDesk != 0 {
		curName, _ = ops.name(curDesk)
	}
	if inputName != "" && strings.EqualFold(inputName, curName) {
		ops.close(inputDesk)
		return inputName, false, nil
	}
	if setErr := ops.set(inputDesk); setErr != nil {
		ops.close(inputDesk)
		return curName, false, setErr
	}
	if curDesk != 0 && curDesk != inputDesk {
		// Close any handle previously opened by AttachInputDesktop; for the
		// process's initial desktop CloseDesktop fails harmlessly.
		ops.close(curDesk)
	}
	return inputName, true, nil
}

func openInputDesktopWithFallback(open func(access uintptr) (uintptr, error)) (uintptr, error) {
	h, err := open(maximumAllowed)
	if h != 0 {
		return h, nil
	}
	h2, err2 := open(desktopFallbackAccess)
	if h2 != 0 {
		return h2, nil
	}
	if err != nil {
		return 0, err
	}
	return 0, err2
}

// AttachInputDesktop attaches the calling OS thread to the active input
// desktop (such as Default, Winlogon, or Screen-saver). The caller must stay
// locked to its OS thread (runtime.LockOSThread). When the thread is already
// on that desktop it skips SetThreadDesktop and returns changed == false.
func AttachInputDesktop() (name string, changed bool, err error) {
	return attachInputDesktop(desktopOps{
		openInput: func() (uintptr, error) {
			return openInputDesktopWithFallback(func(access uintptr) (uintptr, error) {
				h, _, err := openInputDesktop.Call(0, 0, access)
				if h == 0 {
					return 0, err
				}
				return h, nil
			})
		},
		current: CurrentThreadDesktop,
		name:    desktopName,
		set: func(h uintptr) error {
			if r, _, err := setThreadDesktop.Call(h); r == 0 {
				return err
			}
			return nil
		},
		close: func(h uintptr) { closeDesktop.Call(h) },
	})
}

// WakeDisplay pulses the thread execution state so a sleeping display wakes.
func WakeDisplay() {
	setThreadExecutionState.Call(esDisplayRequired | esSystemRequired)
}

// SendSAS dynamically invokes sas.dll's SendSAS(FALSE) to trigger the Secure
// Attention Sequence (Ctrl+Alt+Del).
func SendSAS() error {
	if err := sendSAS.Find(); err != nil {
		return err
	}
	sendSAS.Call(0)
	return nil
}

// DesktopThread runs work sequentially on a dedicated OS thread locked with
// runtime.LockOSThread so SetThreadDesktop persists across calls. Stopping it
// restores the initial desktop handle and terminates the OS thread cleanly.
type DesktopThread struct {
	mu      sync.Mutex
	reqs    chan func()
	reply   chan struct{}
	done    chan struct{}
	stopped bool
}

// NewDesktopThread starts a dedicated locked OS thread for Win32 desktop work.
func NewDesktopThread() *DesktopThread {
	t := &DesktopThread{
		reqs:  make(chan func()),
		reply: make(chan struct{}),
		done:  make(chan struct{}),
	}
	go func() {
		runtime.LockOSThread()
		initDesk := CurrentThreadDesktop()
		defer func() {
			RestoreThreadDesktop(initDesk)
			close(t.done)
		}()
		for fn := range t.reqs {
			func() {
				defer func() { t.reply <- struct{}{} }()
				fn()
			}()
		}
	}()
	return t
}

// Do runs fn synchronously on the locked OS thread.
func (t *DesktopThread) Do(fn func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return
	}
	t.reqs <- fn
	<-t.reply
}

// Stop restores the thread's initial desktop and waits for the worker to exit.
func (t *DesktopThread) Stop() {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return
	}
	t.stopped = true
	close(t.reqs)
	t.mu.Unlock()
	<-t.done
}

// InputDesktopName returns the name of the desktop that takes input, such as
// Default or Winlogon, or an error when it cannot be opened, as from a
// user's process while the secure desktop shows.
func InputDesktopName() (string, error) {
	h, err := openInputDesktopWithFallback(func(access uintptr) (uintptr, error) {
		h, _, err := openInputDesktop.Call(0, 0, access)
		if h == 0 {
			return 0, err
		}
		return h, nil
	})
	if h == 0 {
		return "", err
	}
	defer closeDesktop.Call(h)
	return desktopName(h)
}
