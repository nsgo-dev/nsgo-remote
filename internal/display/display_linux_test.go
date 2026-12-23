package display

import (
	"testing"

	"github.com/nsgo-dev/nsgo-remote/internal/wayland"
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

func TestWlrFollow(t *testing.T) {
	h := &head{scale: 1}
	for _, m := range qemuModes {
		h.modes = append(h.modes, &outputMode{width: m.width, height: m.height, refresh: int32(m.refresh * 1000)})
	}
	h.modes = append(h.modes, &outputMode{width: 1366, height: 768, refresh: 60000})
	h.current = h.modes[1]
	for _, c := range []struct {
		width, height int
		scale         float64
		want          Mode
	}{
		{2000, 1300, 2, Mode{Width: 1920, Height: 1200, Scale: 2}},
		{2400, 1500, 2, Mode{Width: 1280, Height: 800, Scale: 1}},
		{3000, 1880, 2, Mode{Width: 1440, Height: 900, Scale: 1}},
		{3400, 2120, 2, Mode{Width: 1680, Height: 1050, Scale: 1}},
		{1280, 800, 1, Mode{Width: 1280, Height: 800, Scale: 1}},
		// Its exact pixels, which 1.5 does not divide, need no virtual display.
		{1366, 768, 1.5, Mode{Width: 1366, Height: 768, Scale: 1}},
	} {
		mode, ref := wlrFollow(h, c.width, c.height, c.scale)
		if ref == nil {
			t.Fatalf("a %dx%d@%g view changes nothing", c.width, c.height, c.scale)
		}
		if mode.Width != c.want.Width || mode.Height != c.want.Height || mode.Scale != c.want.Scale {
			t.Errorf("a %dx%d@%g view follows %+v, want %+v", c.width, c.height, c.scale, mode, c.want)
		}
		if _, again := wlrFollow(&head{scale: mode.Scale, modes: h.modes, current: ref}, c.width, c.height, c.scale); again != nil {
			t.Errorf("a %dx%d@%g view changes the mode it follows with", c.width, c.height, c.scale)
		}
		h.scale, h.current = mode.Scale, ref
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
