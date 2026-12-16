//go:build darwin && !ios

package host

import (
	"github.com/oneo-me/nsgo-remote/internal/capture"
	"github.com/oneo-me/nsgo-remote/internal/cursor"
	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/internal/encode"
	"github.com/oneo-me/nsgo-remote/internal/inject"
	"github.com/oneo-me/nsgo-remote/internal/macos"
	"github.com/oneo-me/nsgo-remote/internal/rfb"
	"github.com/oneo-me/nsgo-remote/server"
)

// backends returns the macOS backends.
func backends() (server.Config, display.Backend, error) {
	bridge := rfb.NewBridge(rfb.BridgeConfig{
		IsLocked: macos.ScreenLocked,
	})
	cap, err := capture.NewWithBridge(bridge)
	if err != nil {
		return server.Config{}, nil, err
	}
	enc, err := encode.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	inj, err := inject.NewWithBridge(bridge)
	if err != nil {
		return server.Config{}, nil, err
	}
	cur, err := cursor.NewWithBridge(bridge)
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
	}, modes, nil
}
