package display

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// displays are fake displays, whose Set fails for the IDs in broken.
type displays struct {
	modes  map[string]Mode
	broken map[string]bool
	sets   []string // the displays Set set, in order
	fixed  bool
}

func newDisplays() *displays {
	return &displays{modes: map[string]Mode{
		"left":  {Width: 1920, Height: 1080, Scale: 1, Refresh: 60},
		"right": {Width: 2560, Height: 1440, Scale: 1.5, Refresh: 144},
	}, broken: map[string]bool{}}
}

func (d *displays) Modes() (map[string]Mode, error) {
	modes := map[string]Mode{}
	for id, m := range d.modes {
		modes[id] = m
	}
	return modes, nil
}

// Follow follows with left, the primary display, for "".
func (d *displays) Follow(id string, w, h int, scale float64) error {
	if id == "" {
		id = "left"
	}
	if _, ok := d.modes[id]; !ok {
		return errors.New("no such display")
	}
	d.modes[id] = Mode{Width: w, Height: h, Scale: scale}
	return nil
}

func (d *displays) Fixed(string) bool { return d.fixed }

func (d *displays) Set(id string, m Mode) error {
	if d.broken[id] {
		return errors.New("unplugged")
	}
	d.sets = append(d.sets, id)
	d.modes[id] = m
	return nil
}

func journal(t *testing.T) (*Journal, *displays, string) {
	path := filepath.Join(t.TempDir(), "state", "journal.json")
	d := newDisplays()
	return NewJournal(path, d), d, path
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestRestore(t *testing.T) {
	j, d, path := journal(t)
	want, _ := d.Modes()
	if err := j.Restore(); err != nil {
		t.Fatalf("Restore without a journal: %v", err)
	}
	j.Follow(1280, 800, 2)
	if !exists(path) {
		t.Fatal("Follow changed a mode without a journal")
	}
	j.Follow(1024, 768, 1)
	d.modes["right"] = Mode{Width: 800, Height: 600} // the user's own change
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Modes(); got["left"] != want["left"] || got["right"] != want["right"] {
		t.Errorf("restored %v, want %v", got, want)
	}
	if exists(path) {
		t.Error("Restore left the journal")
	}
}

// A journal left by a killed process keeps the modes from before it, which
// a new process restores.
func TestLeftBehind(t *testing.T) {
	j, d, path := journal(t)
	want, _ := d.Modes()
	j.Follow(1280, 800, 2)

	j = NewJournal(path, d)
	j.Follow(1024, 768, 1)
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Modes(); got["left"] != want["left"] {
		t.Errorf("restored %v, want %v from before the first process", got["left"], want["left"])
	}
}

func TestRestoreFails(t *testing.T) {
	j, d, path := journal(t)
	want, _ := d.Modes()
	j.Follow(1280, 800, 2)
	d.broken["right"] = true
	if err := j.Restore(); err == nil {
		t.Fatal("Restore with a mode it cannot set: no error")
	}
	if !exists(path) {
		t.Fatal("a failed Restore deleted the journal")
	}
	if d.modes["left"] != want["left"] {
		t.Errorf("a failed Restore skipped the other display")
	}
	delete(d.broken, "right")
	if err := j.Restore(); err != nil || exists(path) {
		t.Errorf("Restore again: %v, journal left %v", err, exists(path))
	}
}

// Following one display journals only it, so restoring sets back only the
// displays a session changed and leaves a change of the user's to another.
func TestFollowDisplayJournalsOnlyIt(t *testing.T) {
	j, d, path := journal(t)
	want, _ := d.Modes()
	if err := j.FollowDisplay("right", 1280, 800, 2); err != nil {
		t.Fatal(err)
	}
	if d.modes["left"] != want["left"] || d.modes["right"] == want["right"] {
		t.Fatalf("after following right: %v", d.modes)
	}
	journaled, _ := j.read()
	if len(journaled.Modes) != 1 || journaled.Modes["right"] != want["right"] {
		t.Fatalf("journal %v, want right's old mode alone", journaled)
	}
	// Following it again keeps the mode from before the first change.
	j.FollowDisplay("right", 1024, 768, 1)
	if journaled, _ := j.read(); journaled.Modes["right"] != want["right"] {
		t.Errorf("journal after a second follow: %v", journaled)
	}
	d.modes["left"] = Mode{Width: 800, Height: 600} // the user's own change
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	if d.modes["right"] != want["right"] || d.modes["left"] != (Mode{Width: 800, Height: 600}) {
		t.Errorf("restored %v", d.modes)
	}
	if len(d.sets) != 1 || d.sets[0] != "right" || exists(path) {
		t.Errorf("Restore set %v, journal left %v", d.sets, exists(path))
	}
}

// Following each display in turn journals each, and a process killed
// between them leaves both for the next to restore.
func TestFollowDisplaysLeftBehind(t *testing.T) {
	j, d, path := journal(t)
	want, _ := d.Modes()
	j.FollowDisplay("left", 1280, 800, 2)
	j.FollowDisplay("right", 1024, 768, 1)
	if err := j.FollowDisplay("gone", 1024, 768, 1); err == nil {
		t.Error("following a display the backend lacks succeeded")
	}

	j = NewJournal(path, d)
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Modes(); got["left"] != want["left"] || got["right"] != want["right"] {
		t.Errorf("restored %v, want %v", got, want)
	}
}
