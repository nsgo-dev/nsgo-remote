//go:build !windows

package folders

import (
	"os"
	"path/filepath"
	"runtime"
)

// find returns f where the system keeps it: on Linux where the XDG
// user-dirs file says, else in the home folder.
func find(f folder) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "linux" {
		config := os.Getenv("XDG_CONFIG_HOME")
		if config == "" {
			config = filepath.Join(home, ".config")
		}
		if p := userDirs(filepath.Join(config, "user-dirs.dirs"), home, f.xdg); p != "" {
			return p, nil
		}
	}
	return inHome(f)
}
