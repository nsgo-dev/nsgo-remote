package client

import (
	"errors"
	"slices"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// AllDisplays is the ID that shows every display of the server at once, side
// by side as its system arranges them.
const AllDisplays = wire.AllDisplays

// Display is one of the server's displays: Width × Height is its mode in
// physical pixels, and X, Y its place in the picture of all displays.
type Display struct {
	ID, Name      string
	X, Y          int
	Width, Height int
	Scale         float64
	Primary       bool
}

// DisplayList is the server's displays and the one the picture shows, by
// ID or AllDisplays.
type DisplayList struct {
	Displays []Display
	Shown    string
}

// CanSelectDisplay reports whether the server lists its displays and
// switches between them; one that does not shows its primary display.
func (s *Session) CanSelectDisplay() bool { return s.caps.Has(wire.CapDisplays) }

// Displays returns the server's displays as it last listed them, empty
// before it has or when it does not.
func (s *Session) Displays() DisplayList {
	s.displayMu.Lock()
	defer s.displayMu.Unlock()
	l := s.displays
	l.Displays = slices.Clone(l.Displays)
	return l
}

// SelectDisplay asks the server to show display id, or every display with
// AllDisplays; it answers with the displays, and Config.OnDisplays hears
// what it shows. It returns errors.ErrUnsupported for a server that does
// not switch displays.
func (s *Session) SelectDisplay(id string) error {
	if !s.CanSelectDisplay() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.SelectDisplay{ID: id})
}

// DisplaySize is what a server's display is asked for: a size in physical
// pixels at a scale, so half as many points each way at 2. Servers whose
// system has few scales give a whole one best.
type DisplaySize struct {
	Width, Height int
	Scale         float64
}

func (d DisplaySize) view() wire.View {
	return wire.View{Width: uint32(max(d.Width, 0)), Height: uint32(max(d.Height, 0)), Scale: float32(d.Scale)}
}

// Limits says what of a session has no effect at the server.
type Limits struct {
	// NoInput says that input does not reach the server's desktop, as where
	// its user shared the screen without letting others control it.
	NoInput bool
	// NoResize says that no size changes the display shown: it has one mode,
	// the server keeps its displays as they are or cannot set them, all of
	// them are shown, or input does not reach the desktop.
	NoResize bool
}

// Limits returns what of the session has no effect at the server, as far as
// that said. Config.OnLimits hears it change.
func (s *Session) Limits() Limits {
	if l := s.limits.Load(); l != nil {
		return *l
	}
	return Limits{}
}

// giveBackWait is how long a server has to give a display its own mode back
// before the session asks for that mode, a variable for tests.
var giveBackWait = 3 * time.Second

// SetKeepDisplay changes Config.KeepDisplay while the session lasts. Keeping
// the displays, the server gives the one that followed its own mode back, and
// Resize sends no more; following again, the next Resize says to what size. It
// returns errors.ErrUnsupported while ReadOnly is true.
func (s *Session) SetKeepDisplay(keep bool) error {
	if s.ReadOnly() {
		return errors.ErrUnsupported
	}
	s.displayMu.Lock()
	defer s.displayMu.Unlock()
	if keep == s.keep {
		return nil
	}
	s.keep = keep
	if s.stopGiveBack != nil {
		s.stopGiveBack()
		s.stopGiveBack = nil
	}
	if !keep || !s.followed {
		return nil
	}
	s.followed = false
	s.stopGiveBack = time.AfterFunc(giveBackWait, s.giveBack).Stop
	return s.conn.Send(&wire.View{})
}

// giveBack has a server from before a zero view gave the display its own mode
// back follow a view of that mode's size instead.
func (s *Session) giveBack() {
	s.displayMu.Lock()
	defer s.displayMu.Unlock()
	if !s.keep || s.followed || s.ReadOnly() {
		return
	}
	own, ok := s.own[s.displays.Shown]
	i := slices.IndexFunc(s.displays.Displays, func(d Display) bool { return d.ID == s.displays.Shown })
	if !ok || i < 0 {
		return
	}
	if d := s.displays.Displays[i]; d.Width == own.Width && d.Height == own.Height && d.Scale == own.Scale {
		return
	}
	_ = s.conn.Send(&wire.View{Width: uint32(own.Width), Height: uint32(own.Height), Scale: float32(own.Scale)})
}

// displayList keeps and reports the server's displays.
func (s *Session) displayList(m *wire.DisplayList) {
	l := DisplayList{Displays: make([]Display, 0, len(m.Displays)), Shown: m.Shown}
	for _, d := range m.Displays {
		l.Displays = append(l.Displays, Display{
			ID: d.ID, Name: d.Name, X: int(d.X), Y: int(d.Y),
			Width: int(d.Width), Height: int(d.Height), Scale: float64(d.Scale), Primary: d.Primary,
		})
	}
	s.displayMu.Lock()
	s.displays = l
	for _, d := range l.Displays {
		if _, ok := s.own[d.ID]; !ok || !s.changed {
			s.own[d.ID] = d
		}
	}
	s.displayMu.Unlock()
	if s.cfg.OnDisplays != nil {
		s.cfg.OnDisplays(DisplayList{Displays: slices.Clone(l.Displays), Shown: l.Shown})
	}
}
