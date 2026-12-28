//go:build unix

package display

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
	"github.com/nsgo-dev/nsgo-remote/internal/dbus/dbustest"
)

// fakeMutter is Mutter's DisplayConfig with one monitor, or two side by
// side, taking the configurations applied to it.
type fakeMutter struct {
	t     *testing.T
	mu    sync.Mutex
	modes []fakeMode
	// current is each connector's current mode index; scale, x and y each
	// logical monitor's, by its first connector.
	current map[string]int
	scale   map[string]float64
	x       map[string]int
	order   []string
	serial  uint32
	applied [][]any
}

type fakeMode struct {
	w, h    int
	refresh float64
	scales  []float64
}

var mutterModes = []fakeMode{
	{1920, 1080, 60, []float64{1, 1.25, 1.5, 2}},
	{1920, 1080, 50, []float64{1, 1.25, 1.5, 2}},
	{1280, 800, 74.994, []float64{1, 1.25}},
	{1024, 768, 60.004, []float64{1}},
}

func (f *fakeMode) id() string { return fmt.Sprintf("%dx%d@%.3f", f.w, f.h, f.refresh) }

func newFakeMutter(t *testing.T, connectors ...string) *fakeMutter {
	f := &fakeMutter{t: t, modes: mutterModes, current: map[string]int{}, scale: map[string]float64{}, x: map[string]int{}, order: connectors, serial: 1}
	x := 0
	for _, c := range connectors {
		f.current[c] = 2 // 1280x800
		f.scale[c] = 1
		f.x[c] = x
		x += 1280
	}
	return f
}

func (f *fakeMutter) backend() mutterDisplays {
	return mutterDisplays{bus: func() (*dbus.Conn, error) {
		bus, conn := dbustest.New(f.t)
		bus.Handle(mutterIface, "GetCurrentState", f.getState)
		bus.Handle(mutterIface, "ApplyMonitorsConfig", f.apply)
		return conn, nil
	}}
}

func (f *fakeMutter) getState(*dbus.Message) (string, []any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var monitors, logical []any
	for _, c := range f.order {
		spec := []any{c, "RHT", "QEMU Monitor", "0"}
		var modes []any
		for i, m := range f.modes {
			props := map[string]any{}
			if i == f.current[c] {
				props["is-current"] = dbus.MakeVariant(true)
			}
			scales := []any{}
			for _, s := range m.scales {
				scales = append(scales, s)
			}
			modes = append(modes, []any{m.id(), int32(m.w), int32(m.h), m.refresh, m.scales[0], m.scales, props})
		}
		monitors = append(monitors, []any{spec, modes, map[string]any{}})
		logical = append(logical, []any{int32(f.x[c]), int32(0), f.scale[c], uint32(0), c == f.order[0], []any{spec}, map[string]any{}})
	}
	return "ua((ssss)a(siiddada{sv})a{sv})a(iiduba(ssss)a{sv})a{sv}", []any{
		f.serial, monitors, logical,
		map[string]any{"layout-mode": dbus.MakeVariant(uint32(1)), "supports-changing-layout-mode": dbus.MakeVariant(true)},
	}, nil
}

func (f *fakeMutter) apply(m *dbus.Message) (string, []any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m.Body[0] != f.serial || m.Body[1] != uint32(mutterTemporary) {
		return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied", Message: fmt.Sprintf("serial %v method %v", m.Body[0], m.Body[1])}
	}
	if layout, _ := m.Body[3].(map[string]any)["layout-mode"].(dbus.Variant); layout.Value != uint32(1) {
		return "", nil, fmt.Errorf("layout %v", layout)
	}
	f.applied = append(f.applied, m.Body[2].([]any))
	for _, lv := range m.Body[2].([]any) {
		l := lv.([]any)
		mon := l[5].([]any)[0].([]any)
		c, id := mon[0].(string), mon[1].(string)
		i := slices.IndexFunc(f.modes, func(m fakeMode) bool { return m.id() == id })
		if i < 0 {
			return "", nil, fmt.Errorf("no mode %s", id)
		}
		scale := l[2].(float64)
		if !slices.Contains(f.modes[i].scales, scale) {
			return "", nil, fmt.Errorf("scale %g is not supported by %s", scale, id)
		}
		f.current[c], f.scale[c], f.x[c] = i, scale, int(l[0].(int32))
	}
	f.serial++
	return "", nil, nil
}

func TestMutterFollowAndRestore(t *testing.T) {
	f := newFakeMutter(t, "Virtual-1", "Virtual-2")
	b := f.backend()
	modes, err := b.Modes()
	if err != nil {
		t.Fatal(err)
	}
	before := Mode{1280, 800, 1, 74.994}
	if len(modes) != 2 || modes["Virtual-1"] != before {
		t.Fatalf("Modes() = %v", modes)
	}

	j := NewJournal(filepath.Join(t.TempDir(), "journal.json"), b)
	if err := j.Follow(1920, 1080, 1.5); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if mutterModes[f.current["Virtual-1"]].id() != "1920x1080@60.000" || f.scale["Virtual-1"] != 1.5 {
		t.Errorf("following 1920x1080@1.5 set %s at %g", mutterModes[f.current["Virtual-1"]].id(), f.scale["Virtual-1"])
	}
	// The monitor to the right moves to the primary's new logical edge.
	if f.x["Virtual-2"] != 1280 || f.current["Virtual-2"] != 2 {
		t.Errorf("the second monitor is at %d in mode %d", f.x["Virtual-2"], f.current["Virtual-2"])
	}
	applied := len(f.applied)
	f.mu.Unlock()

	// A view the current mode already fits changes nothing.
	if err := j.Follow(1920, 1080, 1.5); err != nil {
		t.Fatal(err)
	}
	if err := j.Follow(1000, 760, 1); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if len(f.applied) != applied+1 || mutterModes[f.current["Virtual-1"]].w != 1024 || f.scale["Virtual-1"] != 1 || f.x["Virtual-2"] != 1024 {
		t.Errorf("following 1000x760@1 applied %d, set mode %d at %g, second at %d", len(f.applied)-applied, f.current["Virtual-1"], f.scale["Virtual-1"], f.x["Virtual-2"])
	}
	f.mu.Unlock()

	// A named monitor follows on its own.
	if err := j.FollowDisplay("Virtual-2", 1920, 1080, 1); err != nil {
		t.Fatal(err)
	}
	if modes, _ := b.Modes(); modes["Virtual-2"].Width != 1920 || modes["Virtual-1"].Width != 1024 {
		t.Errorf("following Virtual-2 left %v", modes)
	}
	if err := j.FollowDisplay("Virtual-9", 1920, 1080, 1); err == nil {
		t.Error("following a missing monitor succeeded")
	}
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	if modes, _ := b.Modes(); modes["Virtual-1"] != before || modes["Virtual-2"] != before {
		t.Errorf("restoring left %v", modes)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.x["Virtual-2"] != 1280 {
		t.Errorf("restoring left the second monitor at %d", f.x["Virtual-2"])
	}
}

// A Retina client's windows on QEMU's display, whose largest mode has fewer
// pixels than they do, change its mode as their logical size changes, in
// whatever order they come.
func TestMutterFollowsLogicalSize(t *testing.T) {
	f := newFakeMutter(t, "Virtual-1")
	f.modes = nil
	for _, m := range qemuModes {
		f.modes = append(f.modes, fakeMode{m.width, m.height, m.refresh, m.scales})
	}
	f.current["Virtual-1"] = 1 // 2048x1152
	b := f.backend()
	views := []struct {
		width, height int
		scale         float64
		want          Mode
	}{
		{2000, 1300, 2, Mode{1920, 1200, 2, 59.885}},
		{2400, 1500, 2, Mode{1280, 800, 1, 74.994}},
		{3000, 1880, 2, Mode{1440, 900, 1, 59.887}},
		{3400, 2120, 2, Mode{1680, 1050, 1, 59.954}},
		{1280, 800, 1, Mode{1280, 800, 1, 74.994}},
		{1920, 1080, 1, Mode{1920, 1080, 1, 60}},
	}
	for _, order := range [][]int{{0, 1, 2, 3, 4, 5}, {3, 0, 2, 0, 1, 0, 4, 0, 5}} {
		for _, i := range order {
			v := views[i]
			if err := b.Follow("", v.width, v.height, v.scale); err != nil {
				t.Fatal(err)
			}
			if modes, _ := b.Modes(); modes["Virtual-1"] != v.want {
				t.Errorf("a %dx%d@%g view set %+v, want %+v", v.width, v.height, v.scale, modes["Virtual-1"], v.want)
			}
		}
	}
}

// A view at scale 1 has the pixels of its mode whatever the monitor's scale.
func TestMutterClientScaleOne(t *testing.T) {
	list := []mutterMode{
		{id: "a", width: 3840, height: 2160, scales: []float64{1, 2}},
		{id: "b", width: 1024, height: 768, scales: []float64{1}},
	}
	modes, _ := mutterCandidates(list, 2, 1)
	if i := ClosestLogical(modes, Mode{3840, 2160, 2, 0}, 1920, 1080, 1); modes[i].Scale != 1 {
		t.Errorf("a 1920x1080@1 view follows %+v", modes[i])
	}
}

func TestMutterCandidates(t *testing.T) {
	list := []mutterMode{
		{id: "a", width: 1920, height: 1080, refresh: 60, scales: []float64{1, 1.25, 1.3333333730697632, 2}},
		{id: "b", width: 800, height: 600, refresh: 60, scales: []float64{1}},
	}
	modes, refs := mutterCandidates(list, 1, 1.33)
	want := []Mode{{1920, 1080, 1, 60}, {1920, 1080, 1.3333333730697632, 60}, {800, 600, 1, 60}}
	if !slices.Equal(modes, want) || refs[1].id != "a" || refs[2].id != "b" {
		t.Errorf("candidates %v", modes)
	}
	if s := nearestScale([]float64{1, 1.25, 1.5}, 1.4); math.Abs(s-1.5) > 1e-9 {
		t.Errorf("nearest scale to 1.4 is %g", s)
	}
}

func TestParseMutterStateRejectsGarbage(t *testing.T) {
	for _, body := range [][]any{
		nil,
		{uint32(1), []any{[]any{"x"}}, []any{}, map[string]any{}},
		{uint32(1), []any{}, []any{[]any{int32(0)}}, map[string]any{}},
	} {
		if _, err := parseMutterState(body); err == nil {
			t.Errorf("parsed %v", body)
		}
	}
}

// fakeKScreen is kscreen-doctor on two outputs.
type fakeKScreen struct {
	mu      sync.Mutex
	current map[string]string
	scale   map[string]float64
	runs    [][]string
}

func (k *fakeKScreen) run(args ...string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.runs = append(k.runs, args)
	if len(args) == 1 && args[0] == "--json" {
		type size struct{ Width, Height int }
		type mode struct {
			ID          string  `json:"id"`
			Name        string  `json:"name"`
			RefreshRate float64 `json:"refreshRate"`
			Size        size    `json:"size"`
		}
		modes := []mode{
			{"1", "1920x1080@60", 60, size{1920, 1080}},
			{"2", "1280x800@75", 74.99, size{1280, 800}},
			{"3", "1024x768@60", 60, size{1024, 768}},
		}
		var outputs []map[string]any
		for i, name := range []string{"Virtual-1", "Virtual-2"} {
			outputs = append(outputs, map[string]any{
				"name": name, "enabled": true, "connected": true, "priority": i + 1,
				"scale": k.scale[name], "currentModeId": k.current[name], "modes": modes,
				"pos": map[string]int{"x": 1280 * i, "y": 0},
			})
		}
		data, _ := json.Marshal(map[string]any{"outputs": outputs})
		return append([]byte("kscreen.doctor: some log\n"), data...), nil
	}
	for _, a := range args {
		parts := strings.SplitN(a, ".", 4)
		if len(parts) != 4 || parts[0] != "output" {
			return nil, fmt.Errorf("bad argument %q", a)
		}
		switch parts[2] {
		case "mode":
			k.current[parts[1]] = parts[3]
		case "scale":
			var s float64
			fmt.Sscan(parts[3], &s)
			k.scale[parts[1]] = s
		}
	}
	return nil, nil
}

func TestKScreenFollowAndRestore(t *testing.T) {
	k := &fakeKScreen{current: map[string]string{"Virtual-1": "2", "Virtual-2": "2"}, scale: map[string]float64{"Virtual-1": 1.5, "Virtual-2": 1}}
	b := kscreenDisplays{run: k.run}
	modes, err := b.Modes()
	if err != nil {
		t.Fatal(err)
	}
	before := Mode{1280, 800, 1.5, 74.99}
	if modes["Virtual-1"] != before || len(modes) != 2 {
		t.Fatalf("Modes() = %v", modes)
	}
	j := NewJournal(filepath.Join(t.TempDir(), "journal.json"), b)
	if err := j.Follow(2560, 1440, 2); err != nil {
		t.Fatal(err)
	}
	k.mu.Lock()
	if k.current["Virtual-1"] != "1" || k.scale["Virtual-1"] != 1.5 || k.current["Virtual-2"] != "2" {
		t.Errorf("following 2560x1440@2 at 1.5 set %v at %v", k.current, k.scale)
	}
	k.mu.Unlock()
	// The same pixels at the client's scale of 1 are a larger window.
	if err := j.Follow(1280, 800, 1); err != nil {
		t.Fatal(err)
	}
	k.mu.Lock()
	if k.current["Virtual-1"] != "1" {
		t.Errorf("following 1280x800@1 at 1.5 set %v", k.current)
	}
	k.scale["Virtual-1"] = 2 // the user changes the scale meanwhile
	k.mu.Unlock()
	if s, err := b.Scale(); s != 2 || err != nil {
		t.Errorf("Scale() = %g, %v", s, err)
	}
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.current["Virtual-1"] != "2" || k.scale["Virtual-1"] != 1.5 {
		t.Errorf("restoring left %v at %v", k.current, k.scale)
	}
	// The unchanged output is left alone.
	last := k.runs[len(k.runs)-2:]
	if !slices.Equal(last[0], []string{"output.Virtual-1.mode.2", "output.Virtual-1.scale.1.5"}) || last[1][0] != "--json" {
		t.Errorf("restored with %v", last)
	}
	k.mu.Unlock()
	if err := b.Follow("Virtual-2", 1024, 768, 1); err != nil {
		t.Fatal(err)
	}
	k.mu.Lock()
	if k.current["Virtual-2"] != "3" || k.current["Virtual-1"] != "2" {
		t.Errorf("following Virtual-2 set %v", k.current)
	}
}

// A client leaving the bus can block GNOME's portal, so the backend stays.
func TestMutterKeepsItsConnection(t *testing.T) {
	f := newFakeMutter(t, "HDMI-1")
	conn, _ := f.backend().bus()
	m := mutterDisplays{bus: func() (*dbus.Conn, error) { return conn, nil }}
	for _, id := range []string{"", "HDMI-1"} {
		if err := m.Follow(id, 1024, 768, 1); err != nil {
			t.Fatal(err)
		}
	}
	if modes, err := m.Modes(); err != nil || modes["HDMI-1"].Width != 1024 {
		t.Errorf("modes %v, %v", modes, err)
	}
}
