package host

import (
	"fmt"
	"runtime"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// DisplayMode is a display's mode: its size in physical pixels, its scale and
// its refresh rate in hertz.
type DisplayMode struct {
	Width, Height int
	Scale         float64 `json:",omitempty"`
	Refresh       float64 `json:",omitempty"`
}

// DisplayBackend lists and sets the modes of a system's displays.
type DisplayBackend interface {
	// Modes returns every display's current mode, by an ID that names the
	// display across processes.
	Modes() (map[string]DisplayMode, error)
	// Follow sets the mode closest to a view of width × height physical
	// pixels at scale.
	Follow(width, height int, scale float64) error
	// Set sets display id's mode.
	Set(id string, mode DisplayMode) error
}

// DisplayFollower is an optional interface a DisplayBackend may implement
// to follow the view with any display a session shows, by the ID its Modes
// gives it. Without it, only the primary display follows. It may implement
// server.FixedDisplay too.
type DisplayFollower interface {
	// FollowDisplay sets display id's mode closest to a view of width ×
	// height physical pixels at scale.
	FollowDisplay(id string, width, height int, scale float64) error
}

// platform returns this system's capture, encoders, injection and cursor,
// and the display modes the journal follows views through. It fails on a
// system whose capture and encoding are yet to be built.
var platform = func() (server.Config, DisplayBackend, error) {
	cfg, modes, err := backends()
	if err == nil && (cfg.Capturer == nil || cfg.Encoders == nil) {
		err = fmt.Errorf("no capture or encoding for %s yet", runtime.GOOS)
	}
	if err != nil {
		return cfg, nil, err
	}
	if modes == nil {
		return cfg, nil, nil
	}
	return cfg, displayFromInternal{modes}, nil
}

// displayFromInternal adapts an internal display.Backend to DisplayBackend.
type displayFromInternal struct{ b display.Backend }

func (d displayFromInternal) Modes() (map[string]DisplayMode, error) {
	modes, err := d.b.Modes()
	if err != nil {
		return nil, err
	}
	out := make(map[string]DisplayMode, len(modes))
	for id, m := range modes {
		out[id] = DisplayMode{Width: m.Width, Height: m.Height, Scale: m.Scale, Refresh: m.Refresh}
	}
	return out, nil
}

func (d displayFromInternal) Follow(width, height int, scale float64) error {
	return d.b.Follow("", width, height, scale)
}

func (d displayFromInternal) FollowDisplay(id string, width, height int, scale float64) error {
	return d.b.Follow(id, width, height, scale)
}

func (d displayFromInternal) Fixed(id string) bool {
	f, ok := d.b.(display.Fixer)
	return ok && f.Fixed(id)
}

func (d displayFromInternal) Set(id string, mode DisplayMode) error {
	return d.b.Set(id, display.Mode{Width: mode.Width, Height: mode.Height, Scale: mode.Scale, Refresh: mode.Refresh})
}

// displayToInternal adapts a DisplayBackend to internal display.Backend.
type displayToInternal struct{ b DisplayBackend }

func (d displayToInternal) Modes() (map[string]display.Mode, error) {
	modes, err := d.b.Modes()
	if err != nil {
		return nil, err
	}
	out := make(map[string]display.Mode, len(modes))
	for id, m := range modes {
		out[id] = display.Mode{Width: m.Width, Height: m.Height, Scale: m.Scale, Refresh: m.Refresh}
	}
	return out, nil
}

func (d displayToInternal) Follow(id string, width, height int, scale float64) error {
	if id == "" {
		return d.b.Follow(width, height, scale)
	}
	if f, ok := d.b.(DisplayFollower); ok {
		return f.FollowDisplay(id, width, height, scale)
	}
	return fmt.Errorf("host: the display backend follows only the primary display, not %s", id)
}

func (d displayToInternal) Fixed(id string) bool {
	f, ok := d.b.(server.FixedDisplay)
	return ok && f.Fixed(id)
}

func (d displayToInternal) Set(id string, mode display.Mode) error {
	return d.b.Set(id, DisplayMode{Width: mode.Width, Height: mode.Height, Scale: mode.Scale, Refresh: mode.Refresh})
}

// noopDisplay leaves the displays alone: for KeepDisplay, and for a custom
// Platform with neither a DisplayBackend nor a server.Display.
type noopDisplay struct{}

func (noopDisplay) Follow(int, int, float64) error { return nil }
func (noopDisplay) Restore() error                 { return nil }
func (noopDisplay) Fixed(string) bool              { return true }

// shownDisplays lists a selector's displays for sessions, each at its place
// in the picture of all, and shows the one a client chooses.
type shownDisplays struct{ sel *display.Selector }

func (d shownDisplays) Displays() ([]server.DisplayInfo, error) {
	list, err := d.sel.List()
	if err != nil {
		return nil, err
	}
	all, err := display.NewTarget(list, display.AllDisplays)
	if err != nil {
		return nil, err
	}
	out := make([]server.DisplayInfo, 0, len(list))
	for _, p := range all.Shown {
		out = append(out, server.DisplayInfo{
			ID: p.ID, Name: p.Name, X: p.Place.Min.X, Y: p.Place.Min.Y,
			Width: p.Width, Height: p.Height, Scale: p.Scale, Primary: p.Primary,
		})
	}
	return out, nil
}

func (d shownDisplays) Show(id string) error { return d.sel.Show(id) }
