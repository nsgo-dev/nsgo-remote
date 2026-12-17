package transfer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// errBadPath reports an entry path that is not a clean relative path.
var errBadPath = errors.New("transfer: an entry path that is not relative")

// splitPath splits a sender's slash-separated relative path into names this
// system can create, refusing paths that climb out or name nothing.
func splitPath(p string, windows bool) ([]string, error) {
	if p == "" || strings.ContainsRune(p, 0) {
		return nil, errBadPath
	}
	parts := strings.Split(p, "/")
	for i, name := range parts {
		if name == "" || name == "." || name == ".." {
			return nil, fmt.Errorf("%w: %q", errBadPath, p)
		}
		if windows {
			name = windowsName(name)
			if name == "" || name == "." || name == ".." {
				return nil, fmt.Errorf("%w: %q", errBadPath, p)
			}
		}
		parts[i] = name
	}
	return parts, nil
}

// windowsName makes name one Windows can create: characters it forbids
// become underscores, trailing dots and spaces go, and a reserved device
// name gets an underscore before it.
func windowsName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(name, ". ")
	stem := strings.ToUpper(name)
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	switch stem {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		name = "_" + name
	}
	return name
}

// candidate returns the n-th name tried for name: itself, then "name (2).ext"
// and on, keeping a file's extension last.
func candidate(name string, dir bool, n int) string {
	if n <= 1 {
		return name
	}
	stem, ext := name, ""
	if !dir {
		if e := filepath.Ext(name); e != "" && e != name {
			stem, ext = name[:len(name)-len(e)], e
		}
	}
	return fmt.Sprintf("%s (%d)%s", stem, n, ext)
}

// maxCandidates bounds the names tried before giving up.
const maxCandidates = 10000

// createUnique creates name in dir, a folder or a file opened for writing,
// under the first candidate name not taken, so nothing there is replaced.
func createUnique(dir, name string, isDir bool, perm os.FileMode) (string, *os.File, error) {
	for n := 1; n <= maxCandidates; n++ {
		path := filepath.Join(dir, candidate(name, isDir, n))
		var err error
		if isDir {
			err = os.Mkdir(path, 0o755)
			if err == nil {
				return path, nil, nil
			}
		} else {
			var f *os.File
			f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
			if err == nil {
				return path, f, nil
			}
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, err
		}
	}
	return "", nil, fmt.Errorf("transfer: no free name for %q in %s", name, dir)
}

// uniqueTops renames repeated top names within one transfer, so two
// dropped folders of the same name stay apart.
func uniqueTops(names []string, dirs []bool) []string {
	seen := map[string]bool{}
	out := make([]string, len(names))
	for i, name := range names {
		for n := 1; ; n++ {
			c := candidate(name, dirs[i], n)
			if !seen[strings.ToLower(c)] {
				seen[strings.ToLower(c)] = true
				out[i] = c
				break
			}
		}
	}
	return out
}
