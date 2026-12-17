package display

import (
	"testing"

	"github.com/oneo-me/nsgo-remote/internal/wayland"
)

func TestCandidates(t *testing.T) {
	list := []*outputMode{
		{width: 1920, height: 1080, refresh: 60000},
		{width: 1920, height: 1080, refresh: 60000},
		{width: 1920, height: 1080, refresh: 59940},
		{width: 1280, height: 720, refresh: 60000},
		{width: 1366, height: 768, refresh: 60000}, // 1.5 divides neither 1280 nor 1366
	}
	modes, refs := candidates(list, 1, 1.5)
	want := []Mode{
		{1920, 1080, 1, 60}, {1920, 1080, 1.5, 60}, {1920, 1080, 1, 59.94}, {1920, 1080, 1.5, 59.94},
		{1280, 720, 1, 60}, {1366, 768, 1, 60},
	}
	if len(modes) != len(want) {
		t.Fatalf("candidates %v, want %v", modes, want)
	}
	for i := range want {
		if modes[i] != want[i] || refs[i].width != want[i].Width {
			t.Errorf("candidate %d is %+v, want %+v", i, modes[i], want[i])
		}
	}
	if i := Closest(modes, modes[0], 1920, 1080, 1.5); modes[i] != (Mode{1920, 1080, 1.5, 60}) {
		t.Errorf("a 1920x1080@1.5 view follows %+v", modes[i])
	}
	if i := Closest(modes, modes[0], 1366, 768, 1.5); modes[i] != (Mode{1366, 768, 1, 60}) {
		t.Errorf("a 1366x768@1.5 view, which 1.5 does not divide, follows %+v", modes[i])
	}
}

// TestWlrModes reads the outputs' modes without changing them; following is
// checked by the server program's Linux test.
func TestWlrModes(t *testing.T) {
	if c, err := wayland.Connect(); err != nil {
		t.Skip(err)
	} else {
		_, ok := c.Find("zwlr_output_manager_v1")
		c.Close()
		if !ok {
			t.Skip("the compositor is no wlroots one")
		}
	}
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer s.conn.Close()
	h := s.primary()
	if h == nil {
		t.Fatal("no output is enabled")
	}
	cur := h.current.mode(h.scale)
	modes, _ := candidates(h.modes, h.scale, 0)
	t.Logf("%s is %+v, of %d modes", h.name, cur, len(modes))
	if i := Closest(modes, cur, cur.Width, cur.Height, cur.Scale); i < 0 || modes[i] != cur {
		t.Errorf("the current mode %+v is not the closest to itself among %v", cur, modes)
	}
	all, err := wlrDisplays{}.Modes()
	if err != nil || all[h.name] != cur {
		t.Errorf("Modes() = %v, %v, want %s at %+v", all, err, h.name, cur)
	}
}

// TestWlrList lists the outputs as sessions show them, the primary one
// first.
func TestWlrList(t *testing.T) {
	// GNOME and KDE offer no output management.
	if s, err := open(); err != nil {
		t.Skip(err)
	} else {
		s.conn.Close()
	}
	list, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 || !list[0].Primary {
		t.Fatalf("outputs %+v, want the primary one first", list)
	}
	for _, d := range list {
		t.Logf("%+v", d)
		if d.Name == "" || d.Width <= 0 || d.Bounds.W <= 0 {
			t.Errorf("%s: %+v", d.ID, d)
		}
	}
}

func TestDisplayName(t *testing.T) {
	for desc, want := range map[string]string{
		"Dell Inc. DELL U2720Q 1234 (DP-1)": "Dell Inc. DELL U2720Q 1234",
		"":                                  "DP-1",
		"Headless output 1":                 "Headless output 1",
	} {
		if got := displayName(&head{name: "DP-1", description: desc}); got != want {
			t.Errorf("%q names %q, want %q", desc, got, want)
		}
	}
}
