//go:build linux && !android

package host

import (
	"github.com/oneo-me/nsgo-remote/internal/capture"
	sysclip "github.com/oneo-me/nsgo-remote/internal/clipboard"
	"github.com/oneo-me/nsgo-remote/internal/cursor"
	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/internal/encode"
	"github.com/oneo-me/nsgo-remote/internal/inject"
	"github.com/oneo-me/nsgo-remote/server"
)

// backends returns the Linux wlroots backends.
func backends() (server.Config, display.Backend, error) {
	// A compositor without ext-image-copy-capture's cursor session paints
	// the cursor into the picture instead.
	cur, curErr := cursor.New()
	cap, err := capture.New(curErr != nil)
	if err != nil {
		return server.Config{}, nil, err
	}
	enc, err := encode.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	inj, err := inject.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	modes, err := display.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	cfg := server.Config{
		Capturer: cap, Encoders: enc, Injector: inj,
		// A compositor without data control leaves the session without one.
		Clipboard: clipboardOrNil(sysclip.New()),
	}
	if curErr == nil {
		cfg.Cursor = cur
	}
	return cfg, modes, nil
}
