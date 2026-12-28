package display

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// fakeVirtuals are fake displays that offer a 1920x1080 and a 1280x720 mode
// each and make virtual displays of any size, which stand in for one.
type fakeVirtuals struct {
	*displays
	made    map[string]Mode // the virtual displays, by ID
	refuse  bool            // AddVirtual fails
	stuck   bool            // RemoveVirtual fails
	added   int
	removed []string
	heard   []string // what OnVirtual heard, as "id=vid"
}

func newVirtuals() *fakeVirtuals {
	return &fakeVirtuals{displays: newDisplays(), made: map[string]Mode{}}
}

var physicalModes = []Mode{{Width: 1920, Height: 1080, Scale: 1, Refresh: 60}, {Width: 1280, Height: 720, Scale: 1, Refresh: 60}}

func (v *fakeVirtuals) Fits(id string, w, h int, scale float64) (bool, error) {
	cur, ok := v.modes[id]
	if !ok {
		return false, errors.New("no such display")
	}
	return Fits(physicalModes, cur, w, h, scale), nil
}

func (v *fakeVirtuals) AddVirtual(id string, w, h int, scale float64) (string, error) {
	if v.refuse {
		return "", errors.New("refused")
	}
	v.added++
	vid := "virtual-" + id
	v.made[vid] = Mode{Width: w, Height: h, Scale: scale}
	return vid, nil
}

func (v *fakeVirtuals) SetVirtual(vid string, w, h int, scale float64) error {
	if _, ok := v.made[vid]; !ok {
		return errors.New("no such virtual display")
	}
	v.made[vid] = Mode{Width: w, Height: h, Scale: scale}
	return nil
}

func (v *fakeVirtuals) RemoveVirtual(id, vid string) error {
	if v.stuck {
		return errors.New("stuck")
	}
	if vid == "" {
		vid = "virtual-" + id
	}
	delete(v.made, vid)
	v.removed = append(v.removed, vid)
	return nil
}

func virtualJournal(t *testing.T) (*Journal, *fakeVirtuals, string) {
	j, _, path := journal(t)
	v := newVirtuals()
	j = NewJournal(path, v)
	j.Virtual = v
	j.OnVirtual = func(id, vid string) { v.heard = append(v.heard, id+"="+vid) }
	return j, v, path
}

func TestFits(t *testing.T) {
	cur := physicalModes[0]
	for _, c := range []struct {
		w, h  int
		scale float64
		fits  bool
	}{
		{1920, 1080, 1, true},
		{1280, 720, 1, true},
		{1280, 720, 2, true}, // the pixels fit, at the display's own scale
		{1334, 876, 1, false},
		{1920, 1200, 1, false},
		{0, 0, 1, false},
	} {
		if got := Fits(physicalModes, cur, c.w, c.h, c.scale); got != c.fits {
			t.Errorf("Fits %dx%d@%g = %v, want %v", c.w, c.h, c.scale, got, c.fits)
		}
	}
}

func TestFixed(t *testing.T) {
	j, v, _ := virtualJournal(t)
	v.fixed = true
	if j.Fixed("left") {
		t.Error("a display a virtual one may stand in for is fixed")
	}
	j.SetNoVirtual(true)
	if !j.Fixed("left") {
		t.Error("a display with one mode is not fixed")
	}
	one := []Mode{{1920, 1080, 1, 60}, {1920, 1080, 1, 50}}
	if !sameSize(one) || !sameSize(nil) || sameSize(append(one, Mode{1920, 1080, 2, 60})) || sameSize(physicalModes) {
		t.Error("sameSize takes modes that differ for one, or refresh rates for modes")
	}
}

func TestWholeScale(t *testing.T) {
	for _, c := range []struct {
		w, h        int
		scale, want float64
	}{
		{1334, 876, 1, 1},
		{2668, 1752, 2, 2},
		{1920, 1080, 1.5, 1.5},
		{1920, 1080, 1.25, 1.25},
		{1335, 877, 2, 1}, // odd sides divide only by 1
		{1000, 700, 0, 1},
	} {
		got := WholeScale(c.w, c.h, c.scale)
		if got != c.want {
			t.Errorf("WholeScale(%d, %d, %g) = %g, want %g", c.w, c.h, c.scale, got, c.want)
		}
		if !whole(c.w, got) || !whole(c.h, got) {
			t.Errorf("WholeScale(%d, %d, %g) = %g leaves partial pixels", c.w, c.h, c.scale, got)
		}
	}
}

// A view a mode fits follows with that mode; one none fits gets a virtual
// display of its size, which a later view resizes and one a mode fits
// again removes.
func TestFollowVirtual(t *testing.T) {
	j, v, _ := virtualJournal(t)
	want := v.modes["left"]
	if err := j.FollowDisplay("left", 1280, 720, 1); err != nil {
		t.Fatal(err)
	}
	if v.added != 0 || v.modes["left"] != (Mode{Width: 1280, Height: 720, Scale: 1}) {
		t.Fatalf("a view a mode fits: %d virtual displays, left at %+v", v.added, v.modes["left"])
	}
	if err := j.FollowDisplay("left", 1334, 876, 2); err != nil {
		t.Fatal(err)
	}
	if v.made["virtual-left"] != (Mode{Width: 1334, Height: 876, Scale: 2}) || !slices.Equal(v.heard, []string{"left=virtual-left"}) {
		t.Fatalf("a view no mode fits: virtual displays %v, heard %v", v.made, v.heard)
	}
	f, _ := j.read()
	if f.Virtual["left"] != "virtual-left" || f.Modes["left"] != want {
		t.Fatalf("journal %+v, want the virtual display and left's first mode", f)
	}
	j.FollowDisplay("left", 1000, 700, 1)
	if v.added != 1 || v.made["virtual-left"] != (Mode{Width: 1000, Height: 700, Scale: 1}) {
		t.Fatalf("resizing: %d made, %v", v.added, v.made)
	}
	j.FollowDisplay("left", 1920, 1080, 1)
	if len(v.made) != 0 || v.modes["left"] != (Mode{Width: 1920, Height: 1080, Scale: 1}) || v.heard[len(v.heard)-1] != "left=" {
		t.Fatalf("a view a mode fits again: %v left, display %+v, heard %v", v.made, v.modes["left"], v.heard)
	}
	if f, _ := j.read(); len(f.Virtual) != 0 {
		t.Errorf("the journal keeps %v", f.Virtual)
	}
}

// Turned off, or failing, virtual displays leave the view to the closest
// mode.
func TestFollowVirtualFallsBack(t *testing.T) {
	j, v, _ := virtualJournal(t)
	j.SetNoVirtual(true)
	j.FollowDisplay("left", 1334, 876, 1)
	if v.added != 0 || v.modes["left"].Width != 1334 {
		t.Fatalf("turned off: %d made, left at %+v", v.added, v.modes["left"])
	}

	j, v, _ = virtualJournal(t)
	v.refuse = true
	if err := j.FollowDisplay("left", 1334, 876, 1); err != nil {
		t.Fatal(err)
	}
	if v.modes["left"].Width != 1334 || len(v.heard) != 0 {
		t.Fatalf("refused: left at %+v, heard %v", v.modes["left"], v.heard)
	}
	if f, _ := j.read(); len(f.Virtual) != 0 || !slices.Equal(v.removed, []string{"virtual-left"}) {
		t.Errorf("a refused virtual display left %v in the journal, removed %v", f.Virtual, v.removed)
	}

	// Turning them off while one stands in removes it as the view next
	// follows.
	j, v, _ = virtualJournal(t)
	j.FollowDisplay("left", 1334, 876, 1)
	j.SetNoVirtual(true)
	j.FollowDisplay("left", 1334, 876, 1)
	if len(v.made) != 0 || v.modes["left"].Width != 1334 {
		t.Errorf("turned off with one standing in: %v, left at %+v", v.made, v.modes["left"])
	}
}

// Restoring removes the virtual displays, from this process or a killed
// one, and keeps the journal while one cannot be removed.
func TestRestoreVirtual(t *testing.T) {
	j, v, path := virtualJournal(t)
	want := v.modes["left"]
	j.FollowDisplay("left", 1280, 720, 1)
	j.FollowDisplay("left", 1334, 876, 1)

	// A new process restores what the killed one left.
	j2 := NewJournal(path, v)
	j2.Virtual = v
	v.stuck = true
	if err := j2.Restore(); err == nil || !exists(path) {
		t.Fatalf("Restore with a virtual display it cannot remove: %v, journal %v", err, exists(path))
	}
	v.stuck = false
	if err := j2.Restore(); err != nil {
		t.Fatal(err)
	}
	if len(v.made) != 0 || v.modes["left"] != want || exists(path) {
		t.Errorf("restored: virtual %v, left %+v, journal %v", v.made, v.modes["left"], exists(path))
	}
}

// A process killed while making a virtual display journals it unnamed,
// which the next process asks the backend to remove by the display alone.
func TestRestoreVirtualBeingMade(t *testing.T) {
	j, v, path := virtualJournal(t)
	data, _ := json.Marshal(journalFile{Modes: map[string]Mode{"left": v.modes["left"]}, Virtual: map[string]string{"left": ""}})
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, data, 0o600)
	v.made["virtual-left"] = Mode{Width: 1, Height: 1}
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	if len(v.made) != 0 || !slices.Equal(v.removed, []string{"virtual-left"}) {
		t.Errorf("removed %v, left %v", v.removed, v.made)
	}
}

// A journal of an earlier version, of modes alone, still restores.
func TestRestoreOldJournal(t *testing.T) {
	j, d, path := journal(t)
	want := d.modes["left"]
	d.modes["left"] = Mode{Width: 800, Height: 600}
	data, _ := json.Marshal(map[string]Mode{"left": want})
	os.MkdirAll(filepath.Dir(path), 0o700)
	os.WriteFile(path, data, 0o600)
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	if d.modes["left"] != want || exists(path) {
		t.Errorf("restored %+v, journal %v", d.modes["left"], exists(path))
	}
}

// A virtual display standing in for a display shows in its place: the
// backends show it, and sessions list it under the display's ID and name.
func TestStandIn(t *testing.T) {
	list := []Info{
		{ID: "main", Name: "Built-in", Primary: true, Bounds: Rect{0, 0, 1440, 900}, Width: 2880, Height: 1800, Scale: 2},
		{ID: "side", Name: "Side", Bounds: Rect{1440, 0, 1920, 1080}, Width: 1920, Height: 1080, Scale: 1},
	}
	system := slices.Clone(list)
	sel := NewSelector(func() ([]Info, error) { return slices.Clone(system), nil })
	sel.List() // the selector sees the displays as they were

	// On macOS, the display mirrors the virtual one, which takes its place
	// as the main display: the system lists the virtual one alone.
	system = []Info{
		{ID: "virtual", Name: "NSGo Remote", Primary: true, Bounds: Rect{0, 0, 1334, 876}, Width: 1334, Height: 876, Scale: 1},
		list[1],
	}
	_, changed := sel.Shown()
	sel.StandIn("main", "virtual")
	select {
	case <-changed:
	default:
		t.Fatal("standing in left the shown display unchanged")
	}
	if id, _ := sel.Shown(); id != "virtual" {
		t.Errorf("the backends show %q for the primary display", id)
	}
	if tg, err := sel.Target(); err != nil || tg.Shown[0].ID != "virtual" || tg.Width != 1334 {
		t.Errorf("target %+v, %v", tg, err)
	}
	got, _ := sel.List()
	want := []Info{{ID: "main", Name: "Built-in", Primary: true, Bounds: Rect{0, 0, 1334, 876}, Width: 1334, Height: 876, Scale: 1}, list[1]}
	if !slices.Equal(got, want) {
		t.Errorf("listed\n%+v, want\n%+v", got, want)
	}
	// Showing the display by its ID shows the virtual one too; another
	// shows as it is.
	sel.Show("main")
	if id, _ := sel.Shown(); id != "virtual" {
		t.Errorf("showing main shows %q", id)
	}
	sel.Show("side")
	if id, _ := sel.Shown(); id != "side" {
		t.Errorf("showing side shows %q", id)
	}
	sel.Show("main")

	// On Hyprland, the headless output joins the outputs beside the one it
	// stands in for, which keeps its place in the list.
	system = append(slices.Clone(list), Info{ID: "HEADLESS", Name: "HEADLESS", Bounds: Rect{3360, 0, 1334, 876}, Width: 1334, Height: 876, Scale: 1})
	sel.StandIn("main", "HEADLESS")
	got, _ = sel.List()
	want = []Info{{ID: "main", Name: "Built-in", Primary: true, Bounds: Rect{3360, 0, 1334, 876}, Width: 1334, Height: 876, Scale: 1}, list[1]}
	if !slices.Equal(got, want) {
		t.Errorf("listed\n%+v, want\n%+v", got, want)
	}

	sel.StandIn("side", "") // a display nothing stands in for: no change
	if id, _ := sel.Shown(); id != "HEADLESS" {
		t.Errorf("ending another display's stand-in shows %q", id)
	}
	system = list
	sel.StandIn("main", "")
	if id, _ := sel.Shown(); id != "main" {
		t.Errorf("after the stand-in ends, the backends show %q", id)
	}
	if got, _ := sel.List(); !slices.Equal(got, list) {
		t.Errorf("after the stand-in ends, listed %+v", got)
	}
}
