package client

import (
	"errors"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// CanSaveData reports whether the server takes SaveData.
func (s *Session) CanSaveData() bool { return s.caps.Has(wire.CapSaveData) }

// SaveData asks the server to send fewer and smaller pictures also where the
// link would carry more, as over a mobile connection that is paid by volume,
// or with false to use what the link has, as a session starts out. With
// PreferSharp the pictures are as sharp as ever and fewer still. A picture
// other sessions see too is sent whole either way. It returns
// errors.ErrUnsupported for a server that does not know it.
func (s *Session) SaveData(on bool) error {
	if !s.CanSaveData() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.SaveData{On: on})
}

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
