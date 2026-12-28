package display

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
)

// Mode is a display's mode: its size in physical pixels, its scale and its
// refresh rate in hertz.
type Mode struct {
	Width, Height int
	Scale         float64 `json:",omitempty"`
	Refresh       float64 `json:",omitempty"`
}

// Backend lists and sets the modes of a system's displays.
type Backend interface {
	// Modes returns every display's current mode, by an ID that names the
	// display across processes.
	Modes() (map[string]Mode, error)
	// Follow sets display id's mode, the primary display's for "", closest
	// to a view of width × height physical pixels at scale.
	Follow(id string, width, height int, scale float64) error
	// Set sets display id's mode.
	Set(id string, mode Mode) error
}

// Fixer is an optional interface a Backend may implement to tell that no view
// changes display id, the primary display for "", since it has one mode.
type Fixer interface{ Fixed(id string) bool }

// Virtuals is an optional interface a Backend may implement to show a view
// none of a display's modes fits on a virtual display of the view's size,
// which stands in for the display: the desktop it showed draws there.
type Virtuals interface {
	// Fits reports whether Follow would give display id a mode of exactly
	// width × height physical pixels.
	Fits(id string, width, height int, scale float64) (bool, error)
	// AddVirtual adds a virtual display of width × height physical pixels
	// at scale in display id's stead and returns the ID List gives it.
	AddVirtual(id string, width, height int, scale float64) (string, error)
	// SetVirtual sets virtual display vid's size and scale.
	SetVirtual(vid string, width, height int, scale float64) error
	// RemoveVirtual removes virtual display vid, giving display id back
	// what it showed. For vid "", it removes any the backend may have made
	// for id before it could name it. Removing a display already gone
	// succeeds.
	RemoveVirtual(id, vid string) error
}

// Journal follows views through a backend, writing the displays' modes to a
// file before the first change and setting them back on Restore. The file
// outlives the process, so a server killed in a session restores the modes
// as it next starts. Virtual displays are journaled before they are made,
// and removed as the modes are restored.
type Journal struct {
	path    string
	backend Backend
	mu      sync.Mutex

	// Virtual, when set, makes and removes virtual displays: views that no
	// mode fits get one unless SetNoVirtual turned them off, and Restore
	// removes those a journal holds either way.
	Virtual Virtuals
	// OnVirtual, when set, hears that virtual display vid stands in for
	// display id, or for vid "" that none does any more.
	OnVirtual func(id, vid string)
	noVirtual bool
}

// SetNoVirtual turns making virtual displays off, or back on; a view
// followed next with one standing in gets the display's own modes back.
func (j *Journal) SetNoVirtual(off bool) {
	j.mu.Lock()
	j.noVirtual = off
	j.mu.Unlock()
}

// journalFile is the journal's content: the displays' modes, and the
// virtual displays standing in for displays, by the display, with "" for
// one being made.
type journalFile struct {
	Modes   map[string]Mode
	Virtual map[string]string `json:",omitempty"`
}

// NewJournal returns a journal in the file at path for backend's displays.
func NewJournal(path string, backend Backend) *Journal {
	return &Journal{path: path, backend: backend}
}

// Path returns the journal's file in the user's state directory.
func Path() (string, error) {
	dir, err := stateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "nsgo-remote", "display-journal.json"), nil
}

func stateDir() (string, error) {
	switch runtime.GOOS {
	case "windows":
		return os.UserCacheDir()
	case "darwin":
		return os.UserConfigDir()
	}
	if dir := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(dir) {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state"), nil
}

// Follow follows the view with the primary display, journaling every
// display's mode first, as FollowDisplay does.
func (j *Journal) Follow(width, height int, scale float64) error {
	return j.FollowDisplay("", width, height, scale)
}

// FollowDisplay writes display id's mode to the journal unless it holds the
// display already, then sets the mode closest to the view, so the journal
// keeps each display's mode from before its first change, and only the
// displays that may have changed. For "", the primary display, it journals
// every display, since which is primary is the backend's to say.
func (j *Journal) FollowDisplay(id string, width, height int, scale float64) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := j.read()
	if err != nil {
		return err
	}
	if f == nil {
		f = &journalFile{Modes: map[string]Mode{}}
	}
	if _, ok := f.Modes[id]; !ok || id == "" {
		modes, err := j.backend.Modes()
		if err != nil {
			return err
		}
		grew := false
		for d, m := range modes {
			if _, ok := f.Modes[d]; !ok && (id == "" || d == id) {
				f.Modes[d], grew = m, true
			}
		}
		if grew {
			if err := j.write(f); err != nil {
				return err
			}
		}
	}
	if j.Virtual != nil && id != "" {
		if done, err := j.followVirtual(f, id, width, height, scale); done || err != nil {
			return err
		}
	}
	return j.backend.Follow(id, width, height, scale)
}

// Fixed reports whether no view changes display id, the primary one for "".
func (j *Journal) Fixed(id string) bool {
	j.mu.Lock()
	virtual := j.Virtual != nil && !j.noVirtual && id != ""
	j.mu.Unlock()
	f, ok := j.backend.(Fixer)
	return !virtual && ok && f.Fixed(id)
}

// followVirtual follows the view with a virtual display in display id's
// stead where no mode of id fits it and virtual displays are on, and
// reports whether it did. A display a mode fits, or one the backend cannot
// make, gets back what it showed, and the view follows with its modes.
func (j *Journal) followVirtual(f *journalFile, id string, width, height int, scale float64) (bool, error) {
	vid, standing := f.Virtual[id]
	fits, err := j.Virtual.Fits(id, width, height, scale)
	// A display a virtual one stands in for may be out of reach, as a
	// mirror on macOS is: the virtual one keeps following.
	if !j.noVirtual && (err == nil && !fits || err != nil && standing) {
		if standing {
			if j.Virtual.SetVirtual(vid, width, height, scale) == nil {
				return true, nil
			}
			return false, j.removeVirtual(f, id, vid)
		}
		if f.Virtual == nil {
			f.Virtual = map[string]string{}
		}
		f.Virtual[id] = ""
		if err := j.write(f); err != nil {
			return true, err
		}
		if vid, err = j.Virtual.AddVirtual(id, width, height, scale); err == nil {
			f.Virtual[id] = vid
			if err := j.write(f); err != nil {
				return true, err
			}
			if j.OnVirtual != nil {
				j.OnVirtual(id, vid)
			}
			return true, nil
		}
		// What a failed one left of itself goes, and the display's own
		// modes follow.
		if err := j.Virtual.RemoveVirtual(id, ""); err != nil {
			return true, err
		}
		delete(f.Virtual, id)
		return false, j.write(f)
	}
	if standing {
		return false, j.removeVirtual(f, id, vid)
	}
	return false, nil
}

// removeVirtual removes the virtual display vid standing in for display id
// and drops it from the journal.
func (j *Journal) removeVirtual(f *journalFile, id, vid string) error {
	if err := j.Virtual.RemoveVirtual(id, vid); err != nil {
		return err
	}
	delete(f.Virtual, id)
	if j.OnVirtual != nil {
		j.OnVirtual(id, "")
	}
	return j.write(f)
}

// read returns the journal, or nil without one. It reads the journals of
// earlier versions, which held the modes alone.
func (j *Journal) read() (*journalFile, error) {
	data, err := os.ReadFile(j.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var f journalFile
	if err := json.Unmarshal(data, &f); err != nil || f.Modes == nil {
		f = journalFile{}
		err = json.Unmarshal(data, &f.Modes)
		if err != nil {
			return nil, fmt.Errorf("display: reading the journal %s: %w", j.path, err)
		}
	}
	if f.Modes == nil {
		f.Modes = map[string]Mode{}
	}
	return &f, nil
}

// write writes the journal to a temporary file and renames it into place, so
// a crash never leaves half a journal.
func (j *Journal) write(content *journalFile) error {
	data, err := json.Marshal(content)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(j.path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(j.path), filepath.Base(j.path)+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), j.path)
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("display: writing the journal: %w", err)
	}
	return nil
}

// Restore removes every virtual display in the journal, sets back every
// mode in it and deletes it, doing nothing without one. A display it cannot
// restore keeps the journal, so the next Restore tries again.
func (j *Journal) Restore() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := j.read()
	if err != nil || f == nil {
		return err
	}
	var errs []error
	for _, id := range slices.Sorted(maps.Keys(f.Virtual)) {
		if j.Virtual == nil {
			continue // a backend without virtual displays has none to remove
		}
		if err := j.removeVirtual(f, id, f.Virtual[id]); err != nil {
			errs = append(errs, fmt.Errorf("display: removing the virtual display for %s: %w", id, err))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(f.Modes)) {
		if err := j.backend.Set(id, f.Modes[id]); err != nil {
			errs = append(errs, fmt.Errorf("display: restoring %s: %w", id, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return os.Remove(j.path)
}
