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

func (d *displays) Follow(w, h int, scale float64) error {
	d.modes["left"] = Mode{Width: w, Height: h, Scale: scale}
	return nil
}

func (d *displays) Set(id string, m Mode) error {
	if d.broken[id] {
		return errors.New("unplugged")
	}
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
