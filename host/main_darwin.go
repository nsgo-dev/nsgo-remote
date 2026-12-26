//go:build darwin && !ios

package host

import (
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

func runMainThread(fn func()) {
	// Without a desktop session, as over SSH, AppKit cannot start and there is
	// nothing to show.
	if macos.EventLoopRunning() || !macos.HasDesktop() {
		fn()
		return
	}
	macos.StartEventLoop()
	go func() {
		defer macos.StopEventLoop()
		defer macos.StayAwake()()
		fn()
	}()
	macos.RunEventLoop()
}
