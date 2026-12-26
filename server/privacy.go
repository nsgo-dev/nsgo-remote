package server

import (
	"context"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// PrivacyScreen covers the server's own displays, so that nobody at them sees
// what the client does, while the picture shows what is beneath. It must leave
// whoever is at the computer a way to lift it, and go when the process does.
// Sessions, also of several servers, may ask for it at once: it is one cover,
// there until the last of them hides it.
type PrivacyScreen interface {
	// Show covers every display and returns once all are, or why they cannot
	// be and nothing is. hide ends this request alone: the cover goes with the
	// last one, and hide returns once it is gone. ended is called at most once,
	// from any goroutine, when the cover goes without hide: with nil because
	// somebody at the computer lifted it, else with why it could not stay.
	Show(ctx context.Context, ended func(err error)) (hide func(), err error)
}

// askPrivate leaves the client's last wish to keepPrivate.
func (s *session) askPrivate(on bool) {
	select {
	case <-s.private:
	default:
	}
	s.private <- on // only receive sends
}

// keepPrivate covers the displays as the client asks, away from receive since
// it takes a while, and shows them again once the session ends, however it
// does.
func (s *session) keepPrivate(ctx context.Context) {
	screen := s.cfg.PrivacyScreen
	var hide func() // while the displays are covered for this session
	defer func() {
		if hide != nil {
			hide()
		}
	}()
	var ended chan error
	tell := func(state wire.PrivacyState, err error) {
		m := &wire.PrivacyScreenState{State: state}
		if err != nil {
			m.Reason = err.Error()
		}
		_ = s.conn.Send(m) // a session that is ending needs no answer
	}
	for {
		select {
		case <-ctx.Done():
			return
		case err := <-ended:
			hide, ended = nil, nil
			if err != nil {
				tell(wire.PrivacyUnavailable, err)
			} else {
				tell(wire.PrivacyLifted, nil)
			}
		case on := <-s.private:
			switch {
			case !on:
				if hide != nil {
					hide()
				}
				hide, ended = nil, nil
				tell(wire.PrivacyOff, nil)
			case hide != nil:
				tell(wire.PrivacyOn, nil)
			case s.readOnly || screen == nil:
				tell(wire.PrivacyUnavailable, nil)
			default:
				c := make(chan error, 1)
				h, err := screen.Show(ctx, func(err error) { c <- err })
				if err != nil {
					tell(wire.PrivacyUnavailable, err)
					continue
				}
				hide, ended = h, c
				tell(wire.PrivacyOn, nil)
			}
		}
	}
}
