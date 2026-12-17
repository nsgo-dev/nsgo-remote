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

// backends returns the Windows backends.
func backends() (server.Config, display.Backend, error) {
	cap, err := capture.New()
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
	cur, err := cursor.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	modes, err := display.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	return server.Config{
		Capturer: cap,
		Encoders: enc,
		Injector: inj,
		Cursor:   cur,
		// A clipboard out of reach leaves the session without one.
		Clipboard: clipboardOrNil(sysclip.New()),
	}, modes, nil
}
