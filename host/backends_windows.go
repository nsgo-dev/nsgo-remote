package host

import (
	"github.com/nsgo-dev/nsgo-remote/internal/audio"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	sysclip "github.com/nsgo-dev/nsgo-remote/internal/clipboard"
	"github.com/nsgo-dev/nsgo-remote/internal/cursor"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/encode"
	"github.com/nsgo-dev/nsgo-remote/internal/inject"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// backends returns the Windows backends.
func backends() (server.Config, display.Backend, error) {
	sel := display.NewSelector(display.List)
	// The primary display's capturer, made now so a server without a
	// desktop fails as it starts, serves its first session.
	first, err := capture.NewDisplay("")
	if err != nil {
		return server.Config{}, nil, err
	}
	cap := capture.NewShown(sel, func(id string, lead bool) (server.Capturer, error) {
		if c := first; c != nil && id == "" {
			first = nil
			return c, nil
		}
		return capture.NewDisplay(id)
	})
	enc, err := encode.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	inj, err := inject.NewShown(sel)
	if err != nil {
		return server.Config{}, nil, err
	}
	if _, err := cursor.New(); err != nil {
		return server.Config{}, nil, err
	}
	cur := cursor.NewShown(sel, func(id string, lead bool) (server.Cursor, error) {
		return cursor.NewDisplay(id)
	})
	modes, err := display.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	return server.Config{
		Capturer: cap,
		Encoders: enc,
		Injector: inj,
		Cursor:   cur,
		Displays: shownDisplays{sel},
		// A clipboard out of reach leaves the session without one.
		Clipboard: clipboardOrNil(sysclip.New()),
		Audio:     audioOrNil(audio.New()),
	}, modes, nil
}
