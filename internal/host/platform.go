package host

import (
	"fmt"
	"runtime"

	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/server"
)

// platform returns this system's capture, encoders, injection and cursor,
// and the display modes the journal follows views through. It fails on a
// system whose capture and encoding are yet to be built.
var platform = func() (server.Config, display.Backend, error) {
	cfg, modes, err := backends()
	if err == nil && (cfg.Capturer == nil || cfg.Encoders == nil) {
		err = fmt.Errorf("no capture or encoding for %s yet", runtime.GOOS)
	}
	return cfg, modes, err
}
