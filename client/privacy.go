package client

import (
	"errors"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// PrivacyState is where the server's privacy screen stands.
type PrivacyState int

const (
	PrivacyOff PrivacyState = iota
	// PrivacyOn covers every display of the server.
	PrivacyOn
	// PrivacyLifted is off because somebody at the server lifted it. It stays
	// off until the client turns it on again.
	PrivacyLifted
	// PrivacyUnavailable is off because the server could not put it up or
	// keep it up.
	PrivacyUnavailable
)

// Privacy is the privacy screen's state, and why it is unavailable where the
// server says so, in English.
type Privacy struct {
	State  PrivacyState
	Reason string
}

// CanPrivacyScreen reports whether the server takes SetPrivacyScreen, which
// it does from the controlling session only. Its system may still have none,
// which Config.OnPrivacy hears once it is asked for.
func (s *Session) CanPrivacyScreen() bool { return s.caps.Has(wire.CapPrivacyScreen) }

// SetPrivacyScreen asks the server to cover its own displays, so that nobody
// at them sees what this session does, or to show them again; the picture
// stays as it is. The cover goes with the session at the latest.
// Config.OnPrivacy hears the answer. It returns errors.ErrUnsupported for a
// server that does not know it.
func (s *Session) SetPrivacyScreen(on bool) error {
	if !s.CanPrivacyScreen() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.PrivacyScreen{On: on})
}

func (s *Session) privacy(m *wire.PrivacyScreenState) {
	if s.cfg.OnPrivacy == nil {
		return
	}
	p := Privacy{State: PrivacyUnavailable, Reason: m.Reason}
	switch m.State {
	case wire.PrivacyOff:
		p.State = PrivacyOff
	case wire.PrivacyOn:
		p.State = PrivacyOn
	case wire.PrivacyLifted:
		p.State = PrivacyLifted
	}
	s.cfg.OnPrivacy(p)
}
