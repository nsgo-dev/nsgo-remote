//go:build linux

package x11

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// RANDR's events after its first, and the masks selecting them.
const (
	RRScreenChangeNotify = 0
	RRNotify             = 1

	rrScreenChangeMask = 1
	rrCrtcChangeMask   = 2
	rrOutputChangeMask = 4
)

// Rotations that turn a CRTC's mode on its side.
const (
	rotate90  = 2
	rotate270 = 8
)

// SetCrtcConfig's statuses.
const (
	rrSuccess           = 0
	rrInvalidConfigTime = 1
)

// ModeInfo is a mode of the screen's resources.
type ModeInfo struct {
	ID            uint32
	Width, Height int
	// Refresh is in hertz, 0 where the server knows no timings, as Xvfb.
	Refresh float64
}

// Resources are the screen's CRTCs, outputs and modes.
type Resources struct {
	ConfigTime uint32
	Crtcs      []uint32
	Outputs    []uint32
	Modes      map[uint32]ModeInfo
}

// Output is an output and the modes it offers.
type Output struct {
	ID                uint32
	Name              string
	Connected         bool
	Crtc              uint32
	Modes             []uint32
	WidthMM, HeightMM int
}

// Crtc is a CRTC's place on the screen and its mode, 0 when it is off.
type Crtc struct {
	ID       uint32
	Area     Area
	Mode     uint32
	Rotation uint16
	Outputs  []uint32
}

// Resources returns the screen's CRTCs, outputs and modes as the server
// last found them.
func (c *Conn) Resources() (*Resources, error) {
	ext, err := c.Init(RandR)
	if err != nil {
		return nil, err
	}
	r, err := c.Call(ext.Major, 25, Body(c.Screen.Root))
	if err != nil {
		return nil, err
	}
	u16 := func(o int) int { return int(binary.LittleEndian.Uint16(r[o:])) }
	u32 := func(o int) uint32 { return binary.LittleEndian.Uint32(r[o:]) }
	res := &Resources{ConfigTime: u32(12), Modes: map[uint32]ModeInfo{}}
	crtcs, outputs, modes, names := u16(16), u16(18), u16(20), u16(22)
	o := 32
	if o+4*crtcs+4*outputs+32*modes+names > len(r) {
		return nil, errors.New("x11: the screen's resources are malformed")
	}
	for range crtcs {
		res.Crtcs = append(res.Crtcs, u32(o))
		o += 4
	}
	for range outputs {
		res.Outputs = append(res.Outputs, u32(o))
		o += 4
	}
	for range modes {
		m := ModeInfo{ID: u32(o), Width: u16(o + 4), Height: u16(o + 6)}
		clock, htotal, vtotal, flags := float64(u32(o+8)), float64(u16(o+16)), float64(u16(o+24)), u32(o+28)
		if flags&0x20 != 0 { // DoubleScan
			vtotal *= 2
		}
		if flags&0x10 != 0 { // Interlace
			vtotal /= 2
		}
		if clock > 0 && htotal > 0 && vtotal > 0 {
			m.Refresh = math.Round(clock/(htotal*vtotal)*1000) / 1000
		}
		res.Modes[m.ID] = m
		o += 32
	}
	return res, nil
}

// Output returns output's state.
func (c *Conn) Output(output, configTime uint32) (*Output, error) {
	ext, err := c.Init(RandR)
	if err != nil {
		return nil, err
	}
	r, err := c.Call(ext.Major, 9, Body(output, configTime))
	if err != nil {
		return nil, err
	}
	u16 := func(o int) int { return int(binary.LittleEndian.Uint16(r[o:])) }
	u32 := func(o int) uint32 { return binary.LittleEndian.Uint32(r[o:]) }
	out := &Output{ID: output, Crtc: u32(12), WidthMM: int(u32(16)), HeightMM: int(u32(20)), Connected: r[24] == 0}
	crtcs, modes, clones, name := u16(26), u16(28), u16(32), u16(34)
	o := 36 + 4*crtcs
	if o+4*modes+4*clones+name > len(r) {
		return nil, errors.New("x11: an output's state is malformed")
	}
	for range modes {
		out.Modes = append(out.Modes, u32(o))
		o += 4
	}
	o += 4 * clones
	out.Name = string(r[o : o+name])
	return out, nil
}

// Crtc returns crtc's state.
func (c *Conn) Crtc(crtc, configTime uint32) (*Crtc, error) {
	ext, err := c.Init(RandR)
	if err != nil {
		return nil, err
	}
	r, err := c.Call(ext.Major, 20, Body(crtc, configTime))
	if err != nil {
		return nil, err
	}
	u16 := func(o int) int { return int(binary.LittleEndian.Uint16(r[o:])) }
	cr := &Crtc{
		ID:   crtc,
		Area: Area{X: int(int16(u16(12))), Y: int(int16(u16(14))), Width: u16(16), Height: u16(18)},
		Mode: binary.LittleEndian.Uint32(r[20:]), Rotation: uint16(u16(24)),
	}
	n := u16(28)
	if 32+4*n > len(r) {
		return nil, errors.New("x11: a CRTC's state is malformed")
	}
	for i := range n {
		cr.Outputs = append(cr.Outputs, binary.LittleEndian.Uint32(r[32+4*i:]))
	}
	return cr, nil
}

// Sideways reports whether the CRTC's rotation turns its mode on its side.
func (cr *Crtc) Sideways() bool { return cr.Rotation&(rotate90|rotate270) != 0 }

// PrimaryOutput returns the output the user made primary, or 0.
func (c *Conn) PrimaryOutput() (uint32, error) {
	ext, err := c.Init(RandR)
	if err != nil {
		return 0, err
	}
	r, err := c.Call(ext.Major, 31, Body(c.Screen.Root))
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(r[8:]), nil
}

// ErrConfigChanged reports a configuration another client changed first.
var ErrConfigChanged = errors.New("x11: the screen's configuration changed meanwhile")

// SetCrtc sets crtc to mode at x, y with rotation on outputs, or turns it
// off with mode 0 and no outputs.
func (c *Conn) SetCrtc(crtc, configTime uint32, x, y int, mode uint32, rotation uint16, outputs []uint32) error {
	ext, err := c.Init(RandR)
	if err != nil {
		return err
	}
	r, err := c.Call(ext.Major, 21, Body(crtc, uint32(0), configTime, int16(x), int16(y), mode, rotation, uint16(0), outputs))
	if err != nil {
		return err
	}
	switch r[1] {
	case rrSuccess:
		return nil
	case rrInvalidConfigTime:
		return ErrConfigChanged
	}
	return fmt.Errorf("x11: the server failed to set CRTC %#x to mode %#x (status %d)", crtc, mode, r[1])
}

// SetScreenSize resizes the screen, which holds every CRTC.
func (c *Conn) SetScreenSize(width, height, widthMM, heightMM int) error {
	ext, err := c.Init(RandR)
	if err != nil {
		return err
	}
	return c.Check(ext.Major, 7, Body(c.Screen.Root, uint16(width), uint16(height), uint32(widthMM), uint32(heightMM)))
}

// Head is an output showing part of the screen, through its CRTC.
type Head struct {
	Output  *Output
	Crtc    *Crtc
	Primary bool
}

// Heads returns the outputs showing part of the screen, and the resources
// they come from.
func (c *Conn) Heads() (*Resources, []Head, error) {
	res, err := c.Resources()
	if err != nil {
		return nil, nil, err
	}
	primary, err := c.PrimaryOutput()
	if err != nil {
		return nil, nil, err
	}
	var heads []Head
	for _, id := range res.Outputs {
		out, err := c.Output(id, res.ConfigTime)
		if err != nil {
			return nil, nil, err
		}
		if !out.Connected || out.Crtc == 0 {
			continue
		}
		cr, err := c.Crtc(out.Crtc, res.ConfigTime)
		if err != nil {
			return nil, nil, err
		}
		if cr.Mode == 0 || cr.Area.Width == 0 || cr.Area.Height == 0 {
			continue
		}
		heads = append(heads, Head{Output: out, Crtc: cr, Primary: id == primary})
	}
	return res, heads, nil
}

// PrimaryHead returns the index of the head the server shows and follows,
// or -1 without heads: the one the user made primary, else the one at the
// screen's top left, so it stays the same across processes.
func PrimaryHead(heads []Head) int {
	best := -1
	for i, h := range heads {
		if h.Primary {
			return i
		}
		if best < 0 {
			best = i
			continue
		}
		a, b := h.Crtc.Area, heads[best].Crtc.Area
		if a.Y < b.Y || a.Y == b.Y && (a.X < b.X || a.X == b.X && h.Output.Name < heads[best].Output.Name) {
			best = i
		}
	}
	return best
}

// PrimaryArea returns the part of the screen the server shows: the primary
// head's, or the whole screen's without RANDR or heads.
func (c *Conn) PrimaryArea() (Area, error) {
	if ext, err := c.Extension(RandR); err == nil && ext.Present {
		if _, heads, err := c.Heads(); err == nil {
			if i := PrimaryHead(heads); i >= 0 {
				return heads[i].Crtc.Area, nil
			}
		}
	}
	a, err := c.Geometry(c.Screen.Root)
	return Area{Width: a.Width, Height: a.Height}, err
}

// WatchArea asks for the events that show the primary area may have
// changed, which AreaChanged tells apart.
func (c *Conn) WatchArea() error {
	if err := c.SelectInput(c.Screen.Root, StructureNotifyMask); err != nil {
		return err
	}
	ext, err := c.Extension(RandR)
	if err != nil || !ext.Present {
		return err
	}
	if _, err := c.Init(RandR); err != nil {
		return nil
	}
	return c.Send(ext.Major, 4, Body(c.Screen.Root, uint16(rrScreenChangeMask|rrCrtcChangeMask|rrOutputChangeMask), uint16(0)))
}

// AreaChanged reports whether e shows the primary area may have changed.
func (c *Conn) AreaChanged(e Event) bool {
	if e.Type == ConfigureNotify {
		return e.Uint32(8) == c.Screen.Root
	}
	c.mu.Lock()
	ext, ok := c.exts[RandR]
	c.mu.Unlock()
	return ok && ext.Present && (e.Type == ext.FirstEvent+RRScreenChangeNotify || e.Type == ext.FirstEvent+RRNotify)
}

// IsXwayland reports whether the server is Xwayland, whose root window
// shows only X clients' windows rather than the desktop.
func (c *Conn) IsXwayland() bool {
	if ext, err := c.Extension("XWAYLAND"); err == nil && ext.Present {
		return true
	}
	if _, heads, err := c.Heads(); err == nil {
		for _, h := range heads {
			if len(h.Output.Name) >= 8 && h.Output.Name[:8] == "XWAYLAND" {
				return true
			}
		}
	}
	return false
}
