//go:build darwin && !ios

package host

import (
	"os"
	"runtime"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

// The main goroutine keeps the main thread, which runs AppKit's event loop
// for the tests that drive this Mac, and their servers, as the app does:
// virtual displays need it.
func init() {
	runtime.LockOSThread()
	runMain = func(run func() int) int {
		if os.Getenv(macOSTest) == "" {
			return run()
		}
		go func() {
			for !macos.EventLoopRunning() {
				time.Sleep(10 * time.Millisecond)
			}
			os.Exit(run())
		}()
		macos.RunEventLoop()
		return 0
	}
}
