package client

import (
	"errors"
	"slices"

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
	s.displayMu.Unlock()
	if s.cfg.OnDisplays != nil {
		s.cfg.OnDisplays(DisplayList{Displays: slices.Clone(l.Displays), Shown: l.Shown})
	}
}
