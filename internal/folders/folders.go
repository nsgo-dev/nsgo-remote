// Package folders finds the signed-in user's folders that received files
// go into: the desktop and downloads, wherever the system keeps them.
package folders

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Desktop returns the desktop of the user running the process.
func Desktop() (string, error) { return find(folderDesktop) }

// Downloads returns the downloads folder of the user running the process.
// iOS and Android keep none an app writes to, so it fails there with
// errors.ErrUnsupported.
func Downloads() (string, error) {
	if runtime.GOOS == "ios" || runtime.GOOS == "android" {
		return "", errors.ErrUnsupported
	}
	return find(folderDownloads)
}

// folder is one of the user's folders, by its name in the home folder and
// its key in the XDG user-dirs file.
type folder struct{ name, xdg string }

var (
	folderDesktop   = folder{"Desktop", "XDG_DESKTOP_DIR"}
	folderDownloads = folder{"Downloads", "XDG_DOWNLOAD_DIR"}
)

// inHome returns f in the home of the user running the process.
func inHome(f folder) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, f.name), nil
}

// userDirs returns the folder the XDG user-dirs file at path names for
// key, relative to home where it starts with $HOME, or "" when it names
// none.
func userDirs(path, home, key string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok || k != key {
			continue
		}
		v = strings.Trim(v, `"`)
		switch {
		case v == "$HOME" || v == "$HOME/":
			return "" // the home folder itself, which XDG means as none
		case strings.HasPrefix(v, "$HOME/"):
			return filepath.Join(home, v[len("$HOME/"):])
		case filepath.IsAbs(v):
			return v
		}
		return ""
	}
	return ""
}
