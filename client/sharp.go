package client

import (
	"errors"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// CanPreferSharp reports whether the server takes PreferSharp.
func (s *Session) CanPreferSharp() bool { return s.caps.Has(wire.CapPreferSharp) }

// PreferSharp asks the server to keep the picture sharp on a link that falls
// behind and send fewer pictures instead, or with false to lower the bit rate
// first, as a session starts out. A picture other sessions see too follows no
// link either way. It returns errors.ErrUnsupported for a server that does
// not know it.
func (s *Session) PreferSharp(on bool) error {
	if !s.CanPreferSharp() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.PreferSharp{On: on})
}
