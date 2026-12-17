package folders

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestUserDirs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-dirs.dirs")
	os.WriteFile(path, []byte(`# written by xdg-user-dirs-update
XDG_DESKTOP_DIR="$HOME/桌面"
XDG_DOWNLOAD_DIR="/data/downloads"
XDG_MUSIC_DIR="$HOME/"
`), 0o644)
	home := filepath.FromSlash("/home/me")
	for key, want := range map[string]string{
		"XDG_DESKTOP_DIR":  filepath.Join(home, "桌面"),
		"XDG_DOWNLOAD_DIR": "/data/downloads",
		"XDG_MUSIC_DIR":    "",
		"XDG_VIDEOS_DIR":   "",
	} {
		if runtime.GOOS == "windows" && want == "/data/downloads" {
			want = "" // not absolute there
		}
		if got := userDirs(path, home, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if got := userDirs(filepath.Join(t.TempDir(), "none"), home, "XDG_DESKTOP_DIR"); got != "" {
		t.Errorf("a missing file named %q", got)
	}
}

func TestDownloads(t *testing.T) {
	p, err := Downloads()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(p) {
		t.Errorf("Downloads = %q", p)
	}
}
