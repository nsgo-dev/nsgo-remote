package main

import (
	"fmt"
	"runtime"

	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/server"
)

// platform returns this system's capture, encoders, injection and cursor,
// and the display modes the journal follows views through. The backends of
// each system are yet to be built.
var platform = func() (server.Config, display.Backend, error) {
	return server.Config{}, nil, fmt.Errorf("no server backend for %s yet", runtime.GOOS)
}
