package server

import (
	"sync"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// InputGate is an optional interface an Injector may implement where the
// system says whether input reaches it, as a desktop portal does by what its
// user shares.
type InputGate interface {
	// WatchInput has f, in place of the last one, hear whether input reaches
	// the system, each time the Capturer starts and that is known. Until then
	// the server holds back the size a view asks for, and it changes no
	// display where input does not reach the system.
	WatchInput(f func(allowed bool))
}

// FixedDisplay is an optional interface a Display may implement to tell that
// no view changes display id, the primary one for "". Without it, one may.
type FixedDisplay interface {
	Fixed(id string) bool
}

// limits tells sessions what has no effect here. Its zero value is ready to
// use, with nothing that does not.
type limits struct {
	mu   sync.Mutex
	now  wire.Limits
	subs map[*session]struct{}
}

// attach has ss hear the limits, if its client takes them.
func (l *limits) attach(ss *session) {
	if !ss.peer.Has(wire.CapLimits) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.subs == nil {
		l.subs = map[*session]struct{}{}
	}
	l.subs[ss] = struct{}{}
	if l.now != (wire.Limits{}) {
		l.sendLocked(ss)
	}
}

func (l *limits) detach(ss *session) {
	l.mu.Lock()
	delete(l.subs, ss)
	l.mu.Unlock()
}

// set changes the limits and tells the sessions if they are others.
func (l *limits) set(change func(*wire.Limits)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	was := l.now
	change(&l.now)
	if l.now == was {
		return
	}
	for ss := range l.subs {
		l.sendLocked(ss)
	}
}

func (l *limits) sendLocked(ss *session) {
	m := l.now
	_ = ss.conn.Send(&m)
}

// gate is what an InputGate said of the capture running.
type gate int

const (
	gateNone gate = iota // the injector is no InputGate
	gateAsking
	gateOpen
	gateShut
)

// ask starts over with the gate as a capture ends, since the next one may ask
// the system's user anew.
func (s *Server) ask() {
	s.dispMu.Lock()
	defer s.dispMu.Unlock()
	s.setGateLocked(gateAsking)
}

// answer takes what the gate says, and follows the view with the display
// shown or gives it its own mode back.
func (s *Server) answer(allowed bool) {
	s.dispMu.Lock()
	defer s.dispMu.Unlock()
	was := s.gate
	if !allowed {
		s.setGateLocked(gateShut)
		if was == gateOpen && s.ctrlView.Width > 0 && s.cfg.Display != nil {
			s.reportFollowLocked(s.cfg.Display.Restore())
		}
		return
	}
	s.setGateLocked(gateOpen)
	if was != gateOpen {
		s.followShownLocked()
	}
}

func (s *Server) setGateLocked(g gate) {
	s.gate = g
	s.checkLimitsLocked()
}

// checkLimitsLocked notes whether input reaches the system and a view can
// change the display shown. The caller holds dispMu.
func (s *Server) checkLimitsLocked() {
	fixed := s.cfg.Display == nil || s.shown == AllDisplays || s.gate == gateShut
	if f, ok := s.cfg.Display.(FixedDisplay); ok && !fixed {
		fixed = f.Fixed(s.shown)
	}
	s.limits.set(func(l *wire.Limits) { l.NoInput, l.NoResize = s.gate == gateShut, fixed })
}
