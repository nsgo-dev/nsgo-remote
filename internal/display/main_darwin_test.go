package display

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

// The main goroutine keeps the main thread, which runs AppKit's event loop
// for the tests that add virtual displays.
func init() { runtime.LockOSThread() }

func TestMain(m *testing.M) {
	if os.Getenv("NSGO_REMOTE_MACOS") == "" {
		os.Exit(m.Run())
	}
	go func() {
		for !macos.EventLoopRunning() {
			time.Sleep(10 * time.Millisecond)
		}
		os.Exit(m.Run())
	}()
	macos.RunEventLoop()
}
