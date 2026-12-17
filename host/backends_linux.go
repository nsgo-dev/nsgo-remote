//go:build linux && !android

package host

import (
	"errors"
	"os"

	"github.com/oneo-me/nsgo-remote/internal/capture"
	sysclip "github.com/oneo-me/nsgo-remote/internal/clipboard"
	"github.com/oneo-me/nsgo-remote/internal/cursor"
	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/internal/encode"
	"github.com/oneo-me/nsgo-remote/internal/inject"
	"github.com/oneo-me/nsgo-remote/server"
)

// backends returns the backends of the Linux desktop the server runs on:
// a wlroots compositor's, else an X11 display's, with X11 first in an X11
// session.
func backends() (server.Config, display.Backend, error) {
	kinds := []func() (server.Config, display.Backend, error){wlrootsBackends, x11Backends}
	if os.Getenv("XDG_SESSION_TYPE") == "x11" {
		kinds[0], kinds[1] = kinds[1], kinds[0]
	}
	var errs []error
	for _, kind := range kinds {
		cfg, modes, err := kind()
		if err == nil {
			return cfg, modes, nil
		}
		errs = append(errs, err)
	}
	return server.Config{}, nil, errors.Join(errs...)
}

// wlrootsBackends returns a wlroots compositor's backends.
func wlrootsBackends() (server.Config, display.Backend, error) {
	// A compositor without ext-image-copy-capture's cursor session paints
	// the cursor into the picture instead.
	_, curErr := cursor.New()
	paint := curErr != nil
	if _, err := capture.New(paint); err != nil {
		return server.Config{}, nil, err
	}
	sel := display.NewSelector(display.List)
	cap := capture.NewShown(sel, func(id string, lead bool) (server.Capturer, error) {
		return capture.NewDisplay(paint, id)
	})
	enc, err := encode.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	inj, err := inject.NewShown(sel)
	if err != nil {
		return server.Config{}, nil, err
	}
	modes, err := display.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	cfg := server.Config{
		Capturer: cap, Encoders: enc, Injector: inj,
		Displays: shownDisplays{sel},
		// A compositor without data control leaves the session without one.
		Clipboard: clipboardOrNil(sysclip.New()),
	}
	if curErr == nil {
		cfg.Cursor = cursor.NewShown(sel, func(id string, lead bool) (server.Cursor, error) {
			return cursor.NewDisplay(id)
		})
	}
	return cfg, modes, nil
}

// x11Backends returns the backends of the X11 display DISPLAY names.
func x11Backends() (server.Config, display.Backend, error) {
	cap, err := capture.NewX11()
	if err != nil {
		return server.Config{}, nil, err
	}
	cur, err := cursor.NewX11()
	if err != nil {
		return server.Config{}, nil, err
	}
	enc, err := encode.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	inj, err := inject.NewX11()
	if err != nil {
		return server.Config{}, nil, err
	}
	// A display without RANDR, as Xvfb built without it, keeps its size.
	modes, err := display.NewX11()
	if err != nil {
		modes = nil
	}
	return server.Config{
		Capturer: cap, Encoders: enc, Injector: inj, Cursor: cur,
		Clipboard: clipboardOrNil(sysclip.NewX11()),
	}, modes, nil
}
