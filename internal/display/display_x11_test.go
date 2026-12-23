//go:build linux && !android

package display

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/internal/x11"
	"github.com/nsgo-dev/nsgo-remote/internal/x11/x11test"
)

func TestX11FollowAndRestore(t *testing.T) {
	s := x11test.New(t)
	d := xDisplays{connect: s.Connect}
	modes, err := d.Modes()
	if err != nil {
		t.Fatal(err)
	}
	before := Mode{Width: 1920, Height: 1080, Refresh: 60}
	if len(modes) != 1 || modes["DP-1"] != before {
		t.Fatalf("modes %v", modes)
	}
	state := func() (uint32, int, int) {
		s.Lock()
		defer s.Unlock()
		return s.Outputs[0].Mode, s.Width, s.Height
	}
	path := filepath.Join(t.TempDir(), "journal.json")
	j := NewJournal(path, d)
	// A smaller mode shrinks the screen.
	if err := j.Follow(1280, 720, 2); err != nil {
		t.Fatal(err)
	}
	if mode, w, h := state(); mode != 0x51 || w != 1280 || h != 720 {
		t.Errorf("after following 1280x720 the output's mode is %#x on a %dx%d screen", mode, w, h)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("no journal: %v", err)
	}
	// A larger one grows it.
	if err := j.Follow(2560, 1440, 1); err != nil {
		t.Fatal(err)
	}
	if mode, w, h := state(); mode != 0x52 || w != 2560 || h != 1440 {
		t.Errorf("after following 2560x1440 the output's mode is %#x on a %dx%d screen", mode, w, h)
	}
	// A view the mode already fits best changes nothing.
	if err := j.Follow(2500, 1400, 1); err != nil {
		t.Fatal(err)
	}
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	if mode, w, h := state(); mode != 0x50 || w != 1920 || h != 1080 {
		t.Errorf("after restoring the output's mode is %#x on a %dx%d screen", mode, w, h)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the journal stayed: %v", err)
	}
	if err := d.Set("HDMI-9", before); err == nil {
		t.Error("an unknown output was set")
	}
	if err := d.Set("DP-1", Mode{Width: 800, Height: 600}); err == nil {
		t.Error("a mode the output lacks was set")
	}
}

// A HiDPI client's view follows by its logical size at the desktop's DPI.
func TestX11FollowsLogicalSize(t *testing.T) {
	s := x11test.New(t)
	d := xDisplays{connect: s.Connect}
	conn, err := s.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, c := range []struct {
		resources string
		want      uint32
	}{
		{"", 0x51}, // 1280x720
		{"*customization:\t-color\nXft.dpi:\t192\n", 0x52}, // 2560x1440
		{"Xft.dpi:\t144\n", 0x50},                          // 1920x1080
	} {
		if err := conn.ChangeProperty(conn.Screen.Root, x11.AtomResourceManager, x11.AtomString, 8, []byte(c.resources), false); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Geometry(conn.Screen.Root); err != nil { // the server took the change
			t.Fatal(err)
		}
		if err := d.Follow("", 2560, 1440, 2); err != nil {
			t.Fatal(err)
		}
		s.Lock()
		mode := s.Outputs[0].Mode
		s.Unlock()
		if mode != c.want {
			t.Errorf("with resources %q a 2560x1440@2 view set mode %#x, want %#x", c.resources, mode, c.want)
		}
	}
}

func TestResourceScale(t *testing.T) {
	for resources, want := range map[string]float64{
		"":                                   1,
		"Xft.dpi: 192":                       2,
		"Xft.antialias:\t1\nXft.dpi:\t120\n": 1.25,
		"Xft.dpi:\t0\n":                      1,
		"Xft.dpi:\t75\n":                     1,
		"Xft.dpi:\tNaN\n":                    1,
		"Xft.dpi:\tlarge\n":                  1,
		"Xft.dpi.other:\t192\n":              1,
	} {
		if got := resourceScale(resources); got != want {
			t.Errorf("resources %q give scale %g, want %g", resources, got, want)
		}
	}
}
