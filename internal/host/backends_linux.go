//go:build linux && !android

package host

import (
	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/internal/inject"
	"github.com/oneo-me/nsgo-remote/server"
)

// backends returns the Linux wlroots backends built so far.
func backends() (server.Config, display.Backend, error) {
	inj, err := inject.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	modes, err := display.New()
	if err != nil {
		return server.Config{}, nil, err
	}
	return server.Config{Injector: inj}, modes, nil
}
