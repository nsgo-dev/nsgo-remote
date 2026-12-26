//go:build darwin && !ios

package host

import (
	"github.com/nsgo-dev/nsgo-remote/internal/audio"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	sysclip "github.com/nsgo-dev/nsgo-remote/internal/clipboard"
	"github.com/nsgo-dev/nsgo-remote/internal/cover"
	"github.com/nsgo-dev/nsgo-remote/internal/cursor"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/encode"
	"github.com/nsgo-dev/nsgo-remote/internal/inject"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
	"github.com/nsgo-dev/nsgo-remote/internal/rfb"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// backends returns the macOS backends.
func backends() (server.Config, display.Backend, error) {
	bridge := rfb.NewBridge(rfb.BridgeConfig{
		IsLocked: macos.ScreenLocked,
	})
	sel := display.NewSelector(display.List)
	// The capturer and cursor of the main display, made now so a missing
	// permission fails as the server starts, serve its first session.
	first, err := capture.NewDisplay(bridge, "")
	if err != nil {
		return server.Config{}, nil, err
	}
	cap := capture.NewShown(sel, func(id string, lead bool) (server.Capturer, error) {
		if c := first; c != nil && id == "" && lead {
			first = nil
			return c, nil
		}
		return capture.NewDisplay(leadBridge(bridge, lead), id)
	})
	enc, err := encode.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	inj, err := inject.NewShown(bridge, sel)
	if err != nil {
		return server.Config{}, nil, err
	}
	cur := cursor.NewShown(sel, func(id string, lead bool) (server.Cursor, error) {
		return cursor.NewDisplay(leadBridge(bridge, lead), id)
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
		Clipboard:     clipboardOrNil(sysclip.New()),
		Audio:         audioOrNil(audio.New()),
		PrivacyScreen: cover.Shared(),
	}, modes, nil
}

// leadBridge returns bridge for the lead of the displays shown, which alone
// shows the locked screen through it, and nil for the others.
func leadBridge(bridge *rfb.Bridge, lead bool) *rfb.Bridge {
	if lead {
		return bridge
	}
	return nil
}
