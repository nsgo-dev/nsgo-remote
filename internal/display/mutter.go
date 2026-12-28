//go:build unix

package display

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
)

const (
	mutterBus   = "org.gnome.Mutter.DisplayConfig"
	mutterPath  = dbus.ObjectPath("/org/gnome/Mutter/DisplayConfig")
	mutterIface = "org.gnome.Mutter.DisplayConfig"
	// mutterTemporary applies a configuration without saving it or asking
	// the user to keep it.
	mutterTemporary     = 1
	mutterLayoutLogical = 1
	// mutterTimeout outlasts the stall GNOME Shell may go through for its
	// portal's 25-second timeout as a killed server's session closes.
	mutterTimeout = 30 * time.Second
)

// mutterDisplays sets GNOME's monitors through Mutter's DisplayConfig, which
// names them by connector, as HDMI-1.
type mutterDisplays struct {
	// bus returns the connection to call on, which stays open.
	bus func() (*dbus.Conn, error)
}

// mutterConn is one connection for the process, kept open: as any client
// leaves the bus while xdg-desktop-portal opens a stream, GNOME's portal can
// block for several of its 25-second timeouts.
var mutterConn struct {
	sync.Mutex
	conn *dbus.Conn
}

func mutterSession() (*dbus.Conn, error) {
	mutterConn.Lock()
	defer mutterConn.Unlock()
	if c := mutterConn.conn; c != nil {
		select {
		case <-c.Done():
		default:
			return c, nil
		}
	}
	c, err := dbus.SessionBus()
	mutterConn.conn = c
	return c, err
}

// NewMutter returns the backend of GNOME's monitors.
func NewMutter() (Backend, error) {
	m := mutterDisplays{bus: mutterSession}
	if _, err := m.state(); err != nil {
		return nil, err
	}
	return m, nil
}

type mutterState struct {
	serial   uint32
	monitors map[string]*mutterMonitor
	logical  []*mutterLogical
	// layout is how logical monitors are sized: 1 in logical pixels, their
	// modes divided by their scale, and 2 in physical ones.
	layout uint32
	// setLayout is whether the configuration may name its layout.
	setLayout bool
}

type mutterMonitor struct {
	connector string
	modes     []mutterMode
	current   *mutterMode
}

type mutterMode struct {
	id            string
	width, height int
	refresh       float64
	scales        []float64
}

type mutterLogical struct {
	x, y      int
	scale     float64
	transform uint32
	primary   bool
	monitors  []string
}

func (m mutterDisplays) state() (*mutterState, error) {
	conn, err := m.bus()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), mutterTimeout)
	defer cancel()
	r, err := conn.Call(ctx, mutterBus, mutterPath, mutterIface, "GetCurrentState", "")
	if err != nil {
		return nil, fmt.Errorf("display: reading Mutter's monitors: %w", err)
	}
	return parseMutterState(r.Body)
}

var errMutterState = errors.New("display: Mutter described its monitors wrongly")

// parseMutterState reads GetCurrentState's reply: (u serial,
// a((ssss)a(siiddada{sv})a{sv}) monitors, a(iiduba(ssss)a{sv}) logical
// monitors, a{sv} properties).
func parseMutterState(body []any) (*mutterState, error) {
	if len(body) != 4 {
		return nil, errMutterState
	}
	st := &mutterState{monitors: map[string]*mutterMonitor{}, layout: mutterLayoutLogical}
	st.serial, _ = body[0].(uint32)
	monitors, _ := body[1].([]any)
	for _, mv := range monitors {
		mon, _ := mv.([]any)
		if len(mon) != 3 {
			return nil, errMutterState
		}
		spec, _ := mon[0].([]any)
		if len(spec) != 4 {
			return nil, errMutterState
		}
		m := &mutterMonitor{}
		m.connector, _ = spec[0].(string)
		current := -1
		modes, _ := mon[1].([]any)
		for _, modev := range modes {
			mode, _ := modev.([]any)
			if len(mode) != 7 {
				return nil, errMutterState
			}
			var md mutterMode
			md.id, _ = mode[0].(string)
			w, _ := mode[1].(int32)
			h, _ := mode[2].(int32)
			md.width, md.height = int(w), int(h)
			md.refresh, _ = mode[3].(float64)
			scales, _ := mode[5].([]any)
			for _, s := range scales {
				if f, ok := s.(float64); ok {
					md.scales = append(md.scales, f)
				}
			}
			props, _ := mode[6].(map[string]any)
			if cur, _ := variant(props, "is-current").(bool); cur {
				current = len(m.modes)
			}
			m.modes = append(m.modes, md)
		}
		if current >= 0 {
			m.current = &m.modes[current]
		}
		st.monitors[m.connector] = m
	}
	logical, _ := body[2].([]any)
	for _, lv := range logical {
		l, _ := lv.([]any)
		if len(l) != 7 {
			return nil, errMutterState
		}
		lm := &mutterLogical{}
		x, _ := l[0].(int32)
		y, _ := l[1].(int32)
		lm.x, lm.y = int(x), int(y)
		lm.scale, _ = l[2].(float64)
		lm.transform, _ = l[3].(uint32)
		lm.primary, _ = l[4].(bool)
		specs, _ := l[5].([]any)
		for _, sv := range specs {
			if spec, _ := sv.([]any); len(spec) == 4 {
				c, _ := spec[0].(string)
				lm.monitors = append(lm.monitors, c)
			}
		}
		st.logical = append(st.logical, lm)
	}
	props, _ := body[3].(map[string]any)
	if v, ok := variant(props, "layout-mode").(uint32); ok {
		st.layout = v
	}
	st.setLayout, _ = variant(props, "supports-changing-layout-mode").(bool)
	return st, nil
}

func variant(m map[string]any, key string) any {
	if v, ok := m[key].(dbus.Variant); ok {
		return v.Value
	}
	return m[key]
}

func (m mutterDisplays) Modes() (map[string]Mode, error) {
	st, err := m.state()
	if err != nil {
		return nil, err
	}
	modes := map[string]Mode{}
	for _, lm := range st.logical {
		for _, c := range lm.monitors {
			if mon := st.monitors[c]; mon != nil && mon.current != nil {
				modes[c] = mon.current.mode(lm.scale)
			}
		}
	}
	return modes, nil
}

func (md *mutterMode) mode(scale float64) Mode {
	return Mode{Width: md.width, Height: md.height, Scale: scale, Refresh: md.refresh}
}

// primary returns the primary logical monitor and its first monitor.
func (st *mutterState) primary() (*mutterLogical, *mutterMonitor) {
	var pick *mutterLogical
	for _, lm := range st.logical {
		if lm.primary || pick == nil {
			pick = lm
		}
		if lm.primary {
			break
		}
	}
	if pick == nil || len(pick.monitors) == 0 {
		return nil, nil
	}
	mon := st.monitors[pick.monitors[0]]
	if mon == nil || mon.current == nil {
		return nil, nil
	}
	return pick, mon
}

// Follow sets monitor id's mode and scale, the primary monitor's for "", to
// those closest to the view's logical size.
func (m mutterDisplays) Follow(id string, width, height int, scale float64) error {
	st, err := m.state()
	if err != nil {
		return err
	}
	lm, mon := st.monitor(id)
	if mon == nil || mon.current == nil {
		return fmt.Errorf("display: no monitor %q is on", id)
	}
	current := mon.current.mode(lm.scale)
	modes, refs := mutterCandidates(mon.modes, lm.scale, scale)
	i := ClosestLogical(modes, current, width, height, scale)
	if i < 0 || modes[i] == current {
		return nil
	}
	return m.apply(st, lm, refs[i], modes[i].Scale)
}

func (m mutterDisplays) Fixed(id string) bool {
	st, err := m.state()
	if err != nil {
		return false
	}
	_, mon := st.monitor(id)
	if mon == nil {
		return false
	}
	var modes []Mode
	for i := range mon.modes {
		for _, s := range mon.modes[i].scales {
			modes = append(modes, mon.modes[i].mode(s))
		}
	}
	return sameSize(modes)
}

// mutterCandidates returns each mode at the supported scales closest to
// followScales'.
func mutterCandidates(list []mutterMode, current, scale float64) ([]Mode, []*mutterMode) {
	var modes []Mode
	var refs []*mutterMode
	for i := range list {
		md := &list[i]
		for _, want := range followScales(current, scale) {
			mode := md.mode(nearestScale(md.scales, want))
			if !slices.Contains(modes, mode) {
				modes = append(modes, mode)
				refs = append(refs, md)
			}
		}
	}
	return modes, refs
}

// nearestScale returns the scale of scales closest to want, or want without
// any.
func nearestScale(scales []float64, want float64) float64 {
	best := want
	for i, s := range scales {
		if i == 0 || math.Abs(math.Log(s/want)) < math.Abs(math.Log(best/want)) {
			best = s
		}
	}
	return best
}

// monitor is find, with the primary monitor for "".
func (st *mutterState) monitor(id string) (*mutterLogical, *mutterMonitor) {
	if id == "" {
		return st.primary()
	}
	return st.find(id)
}

// find returns monitor id and its logical monitor, or nils unless it is on.
func (st *mutterState) find(id string) (*mutterLogical, *mutterMonitor) {
	for _, l := range st.logical {
		if slices.Contains(l.monitors, id) && st.monitors[id] != nil {
			return l, st.monitors[id]
		}
	}
	return nil, nil
}

func (m mutterDisplays) Set(id string, mode Mode) error {
	st, err := m.state()
	if err != nil {
		return err
	}
	lm, mon := st.find(id)
	if mon == nil {
		return fmt.Errorf("display: no monitor %s is on", id)
	}
	var ref *mutterMode
	for i := range mon.modes {
		md := &mon.modes[i]
		if md.width == mode.Width && md.height == mode.Height &&
			(ref == nil || math.Abs(md.refresh-mode.Refresh) < math.Abs(ref.refresh-mode.Refresh)) {
			ref = md
		}
	}
	if ref == nil {
		return fmt.Errorf("display: %s has no mode %dx%d", id, mode.Width, mode.Height)
	}
	scale := mode.Scale
	if scale <= 0 {
		scale = lm.scale
	}
	if scale = nearestScale(ref.scales, scale); ref == mon.current && scale == lm.scale {
		return nil
	}
	return m.apply(st, lm, ref, scale)
}

// apply sets target's monitors to mode md at scale, keeping every other
// logical monitor's mode, and moving those right of or below target by
// how much it grew, so they stay adjacent.
func (m mutterDisplays) apply(st *mutterState, target *mutterLogical, md *mutterMode, scale float64) error {
	oldW, oldH := st.size(target, st.monitors[target.monitors[0]].current, target.scale)
	newW, newH := st.size(target, md, scale)
	var logical []any
	for _, lm := range st.logical {
		x, y, s := lm.x, lm.y, lm.scale
		if lm == target {
			s = scale
		} else {
			if x >= target.x+oldW {
				x += newW - oldW
			}
			if y >= target.y+oldH {
				y += newH - oldH
			}
		}
		var monitors []any
		for _, c := range lm.monitors {
			mon := st.monitors[c]
			if mon == nil || mon.current == nil {
				continue
			}
			id := mon.current.id
			if lm == target {
				// Mirrored monitors take a mode of the same size, at the
				// closest refresh rate.
				id = ""
				best := math.Inf(1)
				for _, o := range mon.modes {
					if d := math.Abs(o.refresh - md.refresh); o.width == md.width && o.height == md.height && d < best {
						id, best = o.id, d
					}
				}
				if id == "" {
					return fmt.Errorf("display: %s has no mode %dx%d", c, md.width, md.height)
				}
			}
			monitors = append(monitors, []any{c, id, map[string]any{}})
		}
		logical = append(logical, []any{int32(x), int32(y), s, lm.transform, lm.primary, monitors})
	}
	props := map[string]any{}
	if st.setLayout {
		props["layout-mode"] = st.layout
	}
	conn, err := m.bus()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), mutterTimeout)
	defer cancel()
	if _, err := conn.Call(ctx, mutterBus, mutterPath, mutterIface, "ApplyMonitorsConfig", "uua(iiduba(ssa{sv}))a{sv}",
		st.serial, uint32(mutterTemporary), logical, props); err != nil {
		return fmt.Errorf("display: setting %s to %dx%d@%g: %w", target.monitors[0], md.width, md.height, scale, err)
	}
	return nil
}

// size returns a logical monitor's size in the layout's units with mode md
// at scale.
func (st *mutterState) size(lm *mutterLogical, md *mutterMode, scale float64) (int, int) {
	w, h := float64(md.width), float64(md.height)
	if lm.transform%2 == 1 { // rotated by 90 or 270 degrees
		w, h = h, w
	}
	if st.layout == mutterLayoutLogical && scale > 0 {
		w, h = w/scale, h/scale
	}
	return int(math.Round(w)), int(math.Round(h))
}
