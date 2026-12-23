//go:build (!darwin && !windows && !linux) || ios || android

package host

import (
	"fmt"
	"runtime"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// backends returns this system's backends built so far: none yet.
func backends() (server.Config, display.Backend, error) {
	return server.Config{}, nil, fmt.Errorf("no server backend for %s yet", runtime.GOOS)
}
