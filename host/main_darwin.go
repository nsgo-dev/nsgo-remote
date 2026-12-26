//go:build darwin && !ios

package host

import (
	"fmt"
	"os"

	"github.com/nsgo-dev/nsgo-remote/internal/cover"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

func runMainThread(fn func()) {
	// Without a desktop session, as over SSH, AppKit cannot start and there is
	// nothing to show.
	if macos.EventLoopRunning() || !macos.HasDesktop() {
		fn()
		return
	}
	cover.Shared().OnStuck(func() {
		fmt.Fprintln(os.Stderr, "nsgo-remote: the privacy screen does not go away, so this program ends")
		macos.ExitNow(1)
	})
	macos.StartEventLoop()
	go func() {
		defer macos.StopEventLoop()
		defer macos.StayAwake()()
		fn()
	}()
	macos.RunEventLoop()
}
