//go:build windows

// Package windows reaches the Win32 functions the Windows backends share
// through syscall, in a process aware of each monitor's DPI so it sees
// physical pixels.
package windows

import (
	"errors"
	"sync"
	"syscall"
	"unsafe"
)

var (
	User32   = syscall.NewLazyDLL("user32.dll")
	Kernel32 = syscall.NewLazyDLL("kernel32.dll")
	Shcore   = syscall.NewLazyDLL("shcore.dll")

	setDpiAwarenessContext = User32.NewProc("SetProcessDpiAwarenessContext")
	getSystemMetrics       = User32.NewProc("GetSystemMetrics")
	processIdToSessionId   = Kernel32.NewProc("ProcessIdToSessionId")

	awareOnce sync.Once
)

// perMonitorAwareV2 is DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2.
const perMonitorAwareV2 = ^uintptr(3) // -4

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
var ErrNoDesktop = errors.New("windows: nsgo-remote runs in session 0, which has no desktop to inject into or display to change; " +
	"run it in the signed-in user's session, such as from a terminal on the desktop or a scheduled task that runs only when the user is logged on")

// ScreenSize returns the primary monitor's size in physical pixels.
func ScreenSize() (width, height int) {
	w, _, _ := getSystemMetrics.Call(0) // SM_CXSCREEN
	h, _, _ := getSystemMetrics.Call(1) // SM_CYSCREEN
	return int(int32(w)), int(int32(h))
}
