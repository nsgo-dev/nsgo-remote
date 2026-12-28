//go:build linux && !android

package display

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo-remote/internal/x11"
)

// xDisplays sets X11 outputs' modes through RANDR, on a connection of its
// own for each call, so each starts from the server's current state.
// Outputs are named as RANDR names them, as DP-1. X11 has no scale of an
// output's own, so modes carry none.
type xDisplays struct {
	connect func() (*x11.Conn, error)
}

// NewX11 returns the backend of this X11 display's outputs.
func NewX11() (Backend, error) {
	d := xDisplays{connect: x11.Connect}
	conn, err := d.open()
	if err != nil {
		return nil, err
	}
	conn.Close()
	return d, nil
}

func (d xDisplays) open() (*x11.Conn, error) {
	conn, err := d.connect()
	if err != nil {
		return nil, err
	}
	if _, err := conn.Init(x11.RandR); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func (d xDisplays) Modes() (map[string]Mode, error) {
	conn, err := d.open()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	res, heads, err := conn.Heads()
	if err != nil {
		return nil, err
	}
	modes := map[string]Mode{}
	for _, h := range heads {
		if m, ok := res.Modes[h.Crtc.Mode]; ok {
			modes[h.Output.Name] = xMode(m)
		}
	}
	return modes, nil
}

func xMode(m x11.ModeInfo) Mode { return Mode{Width: m.Width, Height: m.Height, Refresh: m.Refresh} }

// Follow sets the named output's mode, or the primary's for "", closest to
// the view's logical size at the desktop's scale.
func (d xDisplays) Follow(name string, width, height int, scale float64) error {
	return d.retry(func(conn *x11.Conn, res *x11.Resources, heads []x11.Head) error {
		i := xHead(heads, name)
		if i < 0 {
			return errors.New("display: no output shows the screen")
		}
		h := heads[i]
		modes, ids := xModes(res, h)
		current := xMode(res.Modes[h.Crtc.Mode])
		j := ClosestAt(modes, current, width, height, scale, xScale(conn))
		if j < 0 || ids[j] == h.Crtc.Mode {
			return nil
		}
		return apply(conn, res, heads, i, res.Modes[ids[j]])
	})
}

func (d xDisplays) Fixed(name string) (fixed bool) {
	d.retry(func(conn *x11.Conn, res *x11.Resources, heads []x11.Head) error {
		if i := xHead(heads, name); i >= 0 {
			modes, _ := xModes(res, heads[i])
			fixed = sameSize(modes)
		}
		return nil
	})
	return fixed
}

// xHead returns the index of the named output, or the primary one for "".
func xHead(heads []x11.Head, name string) int {
	if name == "" {
		return x11.PrimaryHead(heads)
	}
	return slices.IndexFunc(heads, func(h x11.Head) bool { return h.Output.Name == name })
}

// xModes returns the modes h's output has, and their IDs.
func xModes(res *x11.Resources, h x11.Head) (modes []Mode, ids []uint32) {
	for _, id := range h.Output.Modes {
		if m, ok := res.Modes[id]; ok {
			modes = append(modes, xMode(m))
			ids = append(ids, id)
		}
	}
	return modes, ids
}

// maxResources bounds the resource database read for the desktop's scale.
const maxResources = 1 << 20

// xScale returns the scale the desktop draws at: Xft.dpi of the X resources
// over 96, which desktops set for a HiDPI screen and toolkits read, or 1
// without a plausible one. The screen's own size in millimeters is no
// source, as servers make it up.
func xScale(conn *x11.Conn) float64 {
	p, err := conn.GetProperty(conn.Screen.Root, x11.AtomResourceManager, false, maxResources)
	if err != nil || p.Format != 8 {
		return 1
	}
	return resourceScale(string(p.Value))
}

func resourceScale(resources string) float64 {
	for line := range strings.Lines(resources) {
		name, value, _ := strings.Cut(line, ":")
		if strings.TrimSpace(name) != "Xft.dpi" {
			continue
		}
		if dpi, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil && dpi >= 96 && dpi <= 8*96 {
			return dpi / 96
		}
		break
	}
	return 1
}

func (d xDisplays) Set(name string, mode Mode) error {
	return d.retry(func(conn *x11.Conn, res *x11.Resources, heads []x11.Head) error {
		for i, h := range heads {
			if h.Output.Name != name {
				continue
			}
			if xMode(res.Modes[h.Crtc.Mode]) == mode {
				return nil
			}
			for _, id := range h.Output.Modes {
				m := res.Modes[id]
				if m.Width == mode.Width && m.Height == mode.Height && math.Abs(m.Refresh-mode.Refresh) < 0.01 {
					return apply(conn, res, heads, i, m)
				}
			}
			return fmt.Errorf("display: output %s offers no mode %dx%d@%g", name, mode.Width, mode.Height, mode.Refresh)
		}
		return fmt.Errorf("display: no output %s shows the screen", name)
	})
}

// retry runs f on the outputs as listed now, again when another client's
// change made them stale.
func (d xDisplays) retry(f func(*x11.Conn, *x11.Resources, []x11.Head) error) error {
	conn, err := d.open()
	if err != nil {
		return err
	}
	defer conn.Close()
	for range 3 {
		res, heads, err := conn.Heads()
		if err != nil {
			return err
		}
		if err = f(conn, res, heads); !errors.Is(err, x11.ErrConfigChanged) {
			return err
		}
	}
	return x11.ErrConfigChanged
}

// apply sets head i's CRTC to mode where it is, resizing the screen to hold
// every CRTC as xrandr does: a CRTC that no longer fits the screen goes off
// while the screen shrinks, and comes back once it is set.
func apply(conn *x11.Conn, res *x11.Resources, heads []x11.Head, i int, mode x11.ModeInfo) error {
	target := heads[i].Crtc
	w, h := mode.Width, mode.Height
	if target.Sideways() {
		w, h = h, w
	}
	width, height := target.Area.X+w, target.Area.Y+h
	for j, o := range heads {
		if j != i {
			width = max(width, o.Crtc.Area.X+o.Crtc.Area.Width)
			height = max(height, o.Crtc.Area.Y+o.Crtc.Area.Height)
		}
	}
	screen, err := conn.Geometry(conn.Screen.Root)
	if err != nil {
		return err
	}
	conn.GrabServer()
	defer conn.UngrabServer()
	err = resize(conn, res, target, width, height, screen, mode.ID)
	if err != nil && !errors.Is(err, x11.ErrConfigChanged) {
		// Leave the output as it was rather than off.
		if now, err := conn.Geometry(conn.Screen.Root); err == nil {
			resize(conn, res, target, screen.Width, screen.Height, now, target.Mode)
		}
	}
	return err
}

// resize sets the screen to width × height and target to mode, turning
// target off first when its old mode would stick out of a smaller screen.
func resize(conn *x11.Conn, res *x11.Resources, target *x11.Crtc, width, height int, screen x11.Area, mode uint32) error {
	if width < screen.Width || height < screen.Height {
		if err := conn.SetCrtc(target.ID, res.ConfigTime, 0, 0, 0, 1, nil); err != nil {
			return err
		}
	}
	if width != screen.Width || height != screen.Height {
		// Keep the screen's dots per inch.
		sc := conn.Screen
		mmW, mmH := width*254/960, height*254/960
		if sc.Width > 0 && sc.Height > 0 && sc.WidthMM > 0 && sc.HeightMM > 0 {
			mmW, mmH = width*sc.WidthMM/sc.Width, height*sc.HeightMM/sc.Height
		}
		if err := conn.SetScreenSize(width, height, mmW, mmH); err != nil {
			return fmt.Errorf("display: resizing the screen to %dx%d: %w", width, height, err)
		}
	}
	return conn.SetCrtc(target.ID, res.ConfigTime, target.Area.X, target.Area.Y, mode, target.Rotation, target.Outputs)
}
