//go:build unix

package display

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"strconv"
)

// kscreenDisplays sets KDE's outputs through kscreen-doctor, KScreen's
// command line, since KWin keeps its output management protocol to its own
// programs. Outputs are named by connector, as HDMI-A-1; their scale stays,
// as KDE's portal takes pointer positions in logical units.
type kscreenDisplays struct {
	run func(args ...string) ([]byte, error)
}

// NewKScreen returns the backend of KDE's outputs.
func NewKScreen() (Backend, error) {
	k := kscreenDisplays{run: func(args ...string) ([]byte, error) {
		cmd := exec.Command("kscreen-doctor", args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil && stderr.Len() > 0 {
			err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(stderr.Bytes()))
		}
		return out, err
	}}
	if _, err := k.outputs(); err != nil {
		return nil, err
	}
	return k, nil
}

type kscreenOutput struct {
	Name          string        `json:"name"`
	Enabled       bool          `json:"enabled"`
	Connected     bool          `json:"connected"`
	Primary       bool          `json:"primary"`
	Priority      int           `json:"priority"`
	Scale         float64       `json:"scale"`
	CurrentModeID string        `json:"currentModeId"`
	Modes         []kscreenMode `json:"modes"`
	Pos           struct {
		X, Y int
	} `json:"pos"`
}

type kscreenMode struct {
	ID          string  `json:"id"`
	RefreshRate float64 `json:"refreshRate"`
	Size        struct {
		Width, Height int
	} `json:"size"`
}

func (m kscreenMode) mode(scale float64) Mode {
	return Mode{Width: m.Size.Width, Height: m.Size.Height, Scale: scale, Refresh: m.RefreshRate}
}

func (o *kscreenOutput) current() *kscreenMode {
	for i := range o.Modes {
		if o.Modes[i].ID == o.CurrentModeID {
			return &o.Modes[i]
		}
	}
	return nil
}

// outputs returns the enabled outputs with a current mode.
func (k kscreenDisplays) outputs() ([]*kscreenOutput, error) {
	out, err := k.run("--json")
	if err != nil {
		return nil, fmt.Errorf("display: running kscreen-doctor: %w", err)
	}
	// kscreen-doctor may log before its JSON.
	if i := bytes.IndexByte(out, '{'); i > 0 {
		out = out[i:]
	}
	var cfg struct {
		Outputs []*kscreenOutput `json:"outputs"`
	}
	if err := json.Unmarshal(out, &cfg); err != nil {
		return nil, fmt.Errorf("display: reading kscreen-doctor's outputs: %w", err)
	}
	var list []*kscreenOutput
	for _, o := range cfg.Outputs {
		if o.Enabled && o.Connected && o.current() != nil {
			list = append(list, o)
		}
	}
	return list, nil
}

func (k kscreenDisplays) Modes() (map[string]Mode, error) {
	list, err := k.outputs()
	if err != nil {
		return nil, err
	}
	modes := map[string]Mode{}
	for _, o := range list {
		modes[o.Name] = o.current().mode(o.Scale)
	}
	return modes, nil
}

// primary returns the output first in KDE's priority, else the one at the
// layout's origin, else the first.
func primary(list []*kscreenOutput) *kscreenOutput {
	var pick *kscreenOutput
	for _, o := range list {
		switch {
		case o.Primary || o.Priority == 1:
			return o
		case pick == nil || o.Pos.X == 0 && o.Pos.Y == 0 && (pick.Pos.X != 0 || pick.Pos.Y != 0):
			pick = o
		}
	}
	return pick
}

// Follow sets output name's mode, the primary output's for "", at its own
// scale.
func (k kscreenDisplays) Follow(name string, width, height int, scale float64) error {
	o, err := k.output(name)
	if err != nil {
		return err
	}
	current := o.current().mode(o.Scale)
	modes, ids := o.modes()
	i := ClosestAt(modes, current, width, height, scale, o.Scale)
	if i < 0 || modes[i] == current {
		return nil
	}
	return k.set(o.Name, ids[i], o.Scale, o.Scale)
}

func (k kscreenDisplays) Fixed(name string) bool {
	o, err := k.output(name)
	if err != nil {
		return false
	}
	modes, _ := o.modes()
	return sameSize(modes)
}

// output returns the enabled output name, the primary one for "".
func (k kscreenDisplays) output(name string) (*kscreenOutput, error) {
	list, err := k.outputs()
	if err != nil {
		return nil, err
	}
	o := primary(list)
	if name != "" {
		o = nil
		for _, c := range list {
			if c.Name == name {
				o = c
			}
		}
	}
	if o == nil {
		return nil, fmt.Errorf("display: no output %q is enabled", name)
	}
	return o, nil
}

// modes returns the output's modes at its scale, and their IDs.
func (o *kscreenOutput) modes() (modes []Mode, ids []string) {
	for _, m := range o.Modes {
		modes = append(modes, m.mode(o.Scale))
		ids = append(ids, m.ID)
	}
	return modes, ids
}

func (k kscreenDisplays) Set(name string, mode Mode) error {
	list, err := k.outputs()
	if err != nil {
		return err
	}
	for _, o := range list {
		if o.Name != name {
			continue
		}
		var ref *kscreenMode
		for i := range o.Modes {
			m := &o.Modes[i]
			if m.Size.Width == mode.Width && m.Size.Height == mode.Height &&
				(ref == nil || math.Abs(m.RefreshRate-mode.Refresh) < math.Abs(ref.RefreshRate-mode.Refresh)) {
				ref = m
			}
		}
		if ref == nil {
			return fmt.Errorf("display: %s has no mode %dx%d", name, mode.Width, mode.Height)
		}
		if ref.ID == o.CurrentModeID && (mode.Scale <= 0 || math.Abs(mode.Scale-o.Scale) <= 1e-3) {
			return nil
		}
		return k.set(name, ref.ID, o.Scale, mode.Scale)
	}
	return fmt.Errorf("display: no output %s is enabled", name)
}

// set sets output name to mode id, and its scale from current to scale.
func (k kscreenDisplays) set(name, id string, current, scale float64) error {
	args := []string{"output." + name + ".mode." + id}
	if scale > 0 && math.Abs(scale-current) > 1e-3 {
		args = append(args, "output."+name+".scale."+strconv.FormatFloat(scale, 'f', -1, 64))
	}
	if _, err := k.run(args...); err != nil {
		return fmt.Errorf("display: setting %s's mode: %w", name, err)
	}
	return nil
}

// Scale returns the primary output's scale, which KDE's portal divides
// pointer positions by.
func (k kscreenDisplays) Scale() (float64, error) {
	list, err := k.outputs()
	if err != nil {
		return 0, err
	}
	if o := primary(list); o != nil && o.Scale > 0 {
		return o.Scale, nil
	}
	return 1, nil
}
