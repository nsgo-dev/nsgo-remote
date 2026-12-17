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

// Journal follows views through a backend, writing the displays' modes to a
// file before the first change and setting them back on Restore. The file
// outlives the process, so a server killed in a session restores the modes
// as it next starts.
type Journal struct {
	path    string
	backend Backend
	mu      sync.Mutex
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
	journaled, err := j.read()
	if err != nil {
		return err
	}
	if _, ok := journaled[id]; !ok || id == "" {
		modes, err := j.backend.Modes()
		if err != nil {
			return err
		}
		if journaled == nil {
			journaled = map[string]Mode{}
		}
		grew := false
		for d, m := range modes {
			if _, ok := journaled[d]; !ok && (id == "" || d == id) {
				journaled[d], grew = m, true
			}
		}
		if grew {
			if err := j.write(journaled); err != nil {
				return err
			}
		}
	}
	return j.backend.Follow(id, width, height, scale)
}

// read returns the journal's modes, or nil without a journal.
func (j *Journal) read() (map[string]Mode, error) {
	data, err := os.ReadFile(j.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var modes map[string]Mode
	if err := json.Unmarshal(data, &modes); err != nil {
		return nil, fmt.Errorf("display: reading the journal %s: %w", j.path, err)
	}
	return modes, nil
}

// write writes the journal to a temporary file and renames it into place, so
// a crash never leaves half a journal.
func (j *Journal) write(modes map[string]Mode) error {
	data, err := json.Marshal(modes)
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

// Restore sets back every mode in the journal and deletes it, doing nothing
// without one. A mode it cannot set keeps the journal, so the next Restore
// tries again.
func (j *Journal) Restore() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	modes, err := j.read()
	if err != nil || modes == nil {
		return err
	}
	var errs []error
	for _, id := range slices.Sorted(maps.Keys(modes)) {
		if err := j.backend.Set(id, modes[id]); err != nil {
			errs = append(errs, fmt.Errorf("display: restoring %s: %w", id, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return os.Remove(j.path)
}
