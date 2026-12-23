package display

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wayland"
)

// Requests and events of wlr-output-management, by opcode.
const (
	managerCreateConfiguration = 0
	managerHead                = 0
	managerDone                = 1

	headName        = 0
	headDescription = 1
	headMode        = 3
	headEnabled     = 4
	headCurrentMode = 5
	headPosition    = 6
	headTransform   = 7
	headScale       = 8
	headFinished    = 9

	modeSize     = 0
	modeRefresh  = 1
	modeFinished = 3

	configEnableHead  = 0
	configDisableHead = 1
	configApply       = 2
	configDestroy     = 4
	configSucceeded   = 0
	configFailed      = 1
	configCancelled   = 2

	configHeadSetMode       = 0
	configHeadSetCustomMode = 1
	configHeadSetScale      = 4

	pointerCreate = 0
	pointerMotion = 0
	pointerFrame  = 4
)

// nudgeEvery is how often apply nudges the pointer while it waits.
const nudgeEvery = 100 * time.Millisecond

// wlrDisplays sets outputs' modes and scales through wlr-output-management,
// on a connection of their own for each call, so each starts from the
// compositor's current state. Outputs are named by their connectors, as
// HDMI-A-1.
type wlrDisplays struct{}

// New returns the backend of this Wayland session's outputs.
func New() (Backend, error) {
	s, err := open()
	if err != nil {
		return nil, err
	}
	s.conn.Close()
	return wlrDisplays{}, nil
}

type head struct {
	id          uint32
	name        string
	description string
	enabled     bool
	x, y        int
	transform   int32
	scale       float64
	modes       []*outputMode
	current     *outputMode
}

type outputMode struct {
	id            uint32
	width, height int
	refresh       int32 // in millihertz, 0 when unknown
}

func (m *outputMode) mode(scale float64) Mode {
	return Mode{Width: m.width, Height: m.height, Scale: scale, Refresh: float64(m.refresh) / 1000}
}

// outputs is the compositor's outputs as a connection first lists them.
type outputs struct {
	conn    *wayland.Conn
	manager uint32
	serial  uint32
	heads   []*head
}

func open() (*outputs, error) {
	conn, err := wayland.Connect()
	if err != nil {
		return nil, err
	}
	g, ok := conn.Find("zwlr_output_manager_v1")
	if !ok {
		conn.Close()
		return nil, errors.New("display: the compositor offers no zwlr_output_manager_v1; following needs a wlroots compositor such as Hyprland or Sway")
	}
	s := &outputs{conn: conn}
	done := false
	s.manager, _ = conn.Bind(g, 4, func(e *wayland.Event) {
		switch e.Opcode {
		case managerHead:
			h := &head{id: e.Uint(), scale: 1}
			s.heads = append(s.heads, h)
			conn.Handle(h.id, func(e *wayland.Event) { s.onHead(h, e) })
		case managerDone:
			s.serial, done = e.Uint(), true
		}
	})
	for !done {
		if err := conn.Roundtrip(); err != nil {
			conn.Close()
			return nil, err
		}
	}
	s.hyprModes()
	return s, nil
}

func (s *outputs) onHead(h *head, e *wayland.Event) {
	switch e.Opcode {
	case headName:
		h.name = e.String()
	case headDescription:
		h.description = e.String()
	case headMode:
		m := &outputMode{id: e.Uint()}
		h.modes = append(h.modes, m)
		s.conn.Handle(m.id, func(e *wayland.Event) {
			switch e.Opcode {
			case modeSize:
				m.width, m.height = int(e.Int()), int(e.Int())
			case modeRefresh:
				m.refresh = e.Int()
			case modeFinished:
				h.modes = slices.DeleteFunc(h.modes, func(o *outputMode) bool { return o == m })
			}
		})
	case headEnabled:
		h.enabled = e.Int() != 0
	case headCurrentMode:
		id := e.Uint()
		for _, m := range h.modes {
			if m.id == id {
				h.current = m
			}
		}
	case headPosition:
		h.x, h.y = int(e.Int()), int(e.Int())
	case headTransform:
		h.transform = e.Int()
	case headScale:
		h.scale = e.Fixed()
	case headFinished:
		s.heads = slices.DeleteFunc(s.heads, func(o *head) bool { return o == h })
	}
}

// primary returns the enabled output the server shows and follows.
func (s *outputs) primary() *head {
	var enabled []*head
	var list []wayland.Output
	for _, h := range s.heads {
		if h.enabled && h.current != nil {
			enabled = append(enabled, h)
			list = append(list, wayland.Output{Name: h.name, X: h.x, Y: h.y})
		}
	}
	if i := wayland.Primary(list); i >= 0 {
		return enabled[i]
	}
	return nil
}

func (wlrDisplays) Modes() (map[string]Mode, error) {
	s, err := open()
	if err != nil {
		return nil, err
	}
	defer s.conn.Close()
	modes := map[string]Mode{}
	for _, h := range s.heads {
		if h.enabled && h.current != nil {
			modes[h.name] = h.current.mode(h.scale)
		}
	}
	return modes, nil
}

// List returns the enabled outputs, the primary one first, with their
// bounds in the layout's logical pixels.
func List() ([]Info, error) {
	s, err := open()
	if err != nil {
		return nil, err
	}
	defer s.conn.Close()
	primary := s.primary()
	var list []Info
	for _, h := range s.heads {
		if !h.enabled || h.current == nil {
			continue
		}
		w, hgt := h.current.width, h.current.height
		if h.transform%2 == 1 { // rotated by 90 or 270 degrees
			w, hgt = hgt, w
		}
		scale := h.scale
		if scale <= 0 {
			scale = 1
		}
		d := Info{
			ID: h.name, Name: displayName(h), Primary: h == primary,
			Bounds: Rect{float64(h.x), float64(h.y), float64(w) / scale, float64(hgt) / scale},
			Width:  w, Height: hgt, Scale: scale,
		}
		if d.Primary {
			list = append([]Info{d}, list...)
		} else {
			list = append(list, d)
		}
	}
	return list, nil
}

// displayName is the output's make and model from its description, which
// ends with its connector in parentheses, or its connector.
func displayName(h *head) string {
	name := strings.TrimSpace(strings.TrimSuffix(h.description, "("+h.name+")"))
	if name == "" {
		return h.name
	}
	return name
}

// output returns the enabled output name, the primary one for "".
func (s *outputs) output(name string) *head {
	if name == "" {
		return s.primary()
	}
	for _, h := range s.heads {
		if h.enabled && h.current != nil && h.name == name {
			return h
		}
	}
	return nil
}

// Follow sets output name's mode and scale, the primary output's for "".
func (wlrDisplays) Follow(name string, width, height int, scale float64) error {
	return retry(func(s *outputs) error {
		h := s.output(name)
		if h == nil {
			return fmt.Errorf("display: no output %q is enabled", name)
		}
		mode, ref := wlrFollow(h, width, height, scale)
		if ref == nil {
			return nil
		}
		return s.apply(h, ref, mode)
	})
}

// wlrFollow returns the mode h follows the view with, or no outputMode to
// stay as it is. A mode of exactly the view's pixels, which Fits promises in
// place of a virtual display, comes first, then the closest logical size.
func wlrFollow(h *head, width, height int, scale float64) (Mode, *outputMode) {
	current := h.current.mode(h.scale)
	modes, refs := candidates(h.modes, h.scale, scale)
	i := Closest(modes, current, width, height, scale)
	if i >= 0 && (modes[i].Width != width || modes[i].Height != height) {
		scales := followScales(h.scale, scale)
		modes, refs = candidates(h.modes, scales[0], scales[1:]...)
		i = ClosestLogical(modes, current, width, height, scale)
	}
	if i < 0 || modes[i] == current {
		return Mode{}, nil
	}
	return modes[i], refs[i]
}

// candidates returns each of an output's modes at the first of scales, and
// at each other one that divides the mode into whole logical pixels, which
// Hyprland requires.
func candidates(list []*outputMode, first float64, others ...float64) ([]Mode, []*outputMode) {
	var modes []Mode
	var refs []*outputMode
	add := func(m *outputMode, s float64) {
		mode := m.mode(s)
		if !slices.Contains(modes, mode) {
			modes = append(modes, mode)
			refs = append(refs, m)
		}
	}
	for _, m := range list {
		add(m, first)
		for _, s := range others {
			if s > 0 && whole(m.width, s) && whole(m.height, s) {
				add(m, s)
			}
		}
	}
	return modes, refs
}

func (wlrDisplays) Set(name string, mode Mode) error {
	return retry(func(s *outputs) error {
		for _, h := range s.heads {
			if h.name != name {
				continue
			}
			var ref *outputMode
			for _, m := range h.modes {
				if m.width == mode.Width && m.height == mode.Height && math.Abs(float64(m.refresh)/1000-mode.Refresh) < 1e-3 {
					ref = m
					break
				}
			}
			return s.apply(h, ref, mode)
		}
		return fmt.Errorf("display: no output %s", name)
	})
}

// errCancelled reports a configuration the compositor's own change made
// stale.
var errCancelled = errors.New("display: the compositor cancelled the configuration")

// retry runs f on the outputs as listed now, again when a change of the
// compositor's cancels it.
func retry(f func(*outputs) error) error {
	var err error
	for range 3 {
		var s *outputs
		if s, err = open(); err != nil {
			return err
		}
		err = f(s)
		s.conn.Close()
		if !errors.Is(err, errCancelled) {
			return err
		}
	}
	return err
}

// apply sets target's mode to ref, or to a custom one of mode's size and
// refresh without ref, and its scale to mode's, keeping every other output
// as it is.
func (s *outputs) apply(target *head, ref *outputMode, mode Mode) error {
	result := -1
	config := s.conn.NewObject(func(e *wayland.Event) { result = int(e.Opcode) })
	s.conn.Request(s.manager, managerCreateConfiguration, config, s.serial)
	for _, h := range s.heads {
		if h != target && !h.enabled {
			s.conn.Request(config, configDisableHead, h.id)
			continue
		}
		ch := s.conn.NewObject(nil)
		s.conn.Request(config, configEnableHead, ch, h.id)
		if h != target {
			continue
		}
		if ref != nil {
			s.conn.Request(ch, configHeadSetMode, ref.id)
		} else {
			s.conn.Request(ch, configHeadSetCustomMode, int32(mode.Width), int32(mode.Height), int32(math.Round(mode.Refresh*1000)))
		}
		if mode.Scale > 0 {
			s.conn.Request(ch, configHeadSetScale, wayland.Fixed(mode.Scale))
		}
	}
	s.conn.Request(config, configApply)
	stop := s.nudge()
	for result < 0 {
		if err := s.conn.Dispatch(); err != nil {
			stop()
			return err
		}
	}
	stop()
	s.conn.Request(config, configDestroy)
	switch result {
	case configSucceeded:
		return s.conn.Roundtrip()
	case configCancelled:
		return errCancelled
	}
	return fmt.Errorf("display: the compositor failed to set %s to %dx%d@%g", target.name, mode.Width, mode.Height, mode.Scale)
}

// nudge moves the pointer a pixel and back until stop is called. Hyprland
// applies a configuration, and reports it applied, only as it next draws
// a frame, which a still screen may not for a minute; the pointer's move
// draws one.
func (s *outputs) nudge() (stop func()) {
	g, ok := s.conn.Find("zwlr_virtual_pointer_manager_v1")
	if !ok {
		return func() {}
	}
	manager, _ := s.conn.Bind(g, 1, nil)
	pointer := s.conn.NewObject(nil)
	s.conn.Request(manager, pointerCreate, uint32(0), pointer)
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		start := time.Now()
		for t := time.NewTicker(nudgeEvery); ; {
			select {
			case <-done:
				t.Stop()
				return
			case <-t.C:
			}
			ms := uint32(time.Since(start).Milliseconds())
			for _, d := range []wayland.Fixed{1, -1} {
				s.conn.Request(pointer, pointerMotion, ms, d, wayland.Fixed(0))
				s.conn.Request(pointer, pointerFrame)
			}
		}
	}()
	return func() { close(done); <-finished }
}
