package display

import (
	"testing"
	"unsafe"
)

func TestWinLayout(t *testing.T) {
	var dm devMode
	if s := unsafe.Sizeof(dm); s != 220 {
		t.Errorf("DEVMODEW is %d bytes, want 220", s)
	}
	for name, c := range map[string][2]uintptr{
		"dmFields":           {unsafe.Offsetof(dm.fields), 72},
		"dmPosition":         {unsafe.Offsetof(dm.x), 76},
		"dmBitsPerPel":       {unsafe.Offsetof(dm.bitsPerPel), 168},
		"dmPelsWidth":        {unsafe.Offsetof(dm.width), 172},
		"dmDisplayFrequency": {unsafe.Offsetof(dm.frequency), 184},
	} {
		if c[0] != c[1] {
			t.Errorf("%s is at %d, want %d", name, c[0], c[1])
		}
	}
	if s := unsafe.Sizeof(displayDevice{}); s != 840 {
		t.Errorf("DISPLAY_DEVICEW is %d bytes, want 840", s)
	}
}

// TestWinModes reads the displays' modes without changing them; following
// is checked by the server program's Windows test.
func TestWinModes(t *testing.T) {
	d, err := New()
	if err != nil {
		t.Skip(err)
	}
	modes, err := d.Modes()
	if err != nil {
		t.Fatal(err)
	}
	if len(modes) == 0 {
		t.Fatal("no display has a mode")
	}
	for _, a := range adapters() {
		cur, ok := a.current()
		if !ok {
			t.Fatalf("%s has no current mode", a.id)
		}
		list, _ := a.modes(cur)
		t.Logf("%s (primary %v) is %+v, of %d modes", a.id, a.primary, modes[a.id], len(list))
		if i := Closest(list, modeOf(cur), int(cur.width), int(cur.height), 0); i < 0 || list[i] != modeOf(cur) {
			t.Errorf("the current mode %+v is not the closest to itself among %v", modeOf(cur), list)
		}
		if m := modes[a.id]; m.Scale < 1 {
			t.Errorf("%s has scale %g", a.id, m.Scale)
		}
	}
}

func TestScaledTarget(t *testing.T) {
	cases := []struct {
		name         string
		w, h         int
		clientScale  float64
		winScale     float64
		wantW, wantH int
	}{
		// 2x Retina client (1280x720pt -> 2560x1440px) against Windows DPI settings.
		{"2x_client_100%_win", 2560, 1440, 2.0, 1.0, 1280, 720},
		{"2x_client_125%_win", 2560, 1440, 2.0, 1.25, 1600, 900},
		{"2x_client_150%_win", 2560, 1440, 2.0, 1.5, 1920, 1080},
		{"2x_client_200%_win", 2560, 1440, 2.0, 2.0, 2560, 1440},

		// 1x client (1280x720px) against Windows DPI settings.
		{"1x_client_100%_win", 1280, 720, 1.0, 1.0, 1280, 720},
		{"1x_client_125%_win", 1280, 720, 1.0, 1.25, 1600, 900},
		{"1x_client_150%_win", 1280, 720, 1.0, 1.5, 1920, 1080},
		{"1x_client_200%_win", 1280, 720, 1.0, 2.0, 2560, 1440},

		// Non-positive scales leave dimensions unchanged.
		{"zero_client_scale", 1920, 1080, 0, 1.0, 1920, 1080},
		{"zero_win_scale", 1920, 1080, 2.0, 0, 1920, 1080},

		// Tiny dimensions clamp to at least 1x1.
		{"clamp_min_1", 1, 1, 4.0, 1.0, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotW, gotH := scaledTarget(tc.w, tc.h, tc.clientScale, tc.winScale)
			if gotW != tc.wantW || gotH != tc.wantH {
				t.Errorf("scaledTarget(%d,%d, %g, %g) = (%d,%d), want (%d,%d)",
					tc.w, tc.h, tc.clientScale, tc.winScale, gotW, gotH, tc.wantW, tc.wantH)
			}
		})
	}
}

// TestWinList lists the displays as sessions show them, the primary one
// first at the desktop's origin.
func TestWinList(t *testing.T) {
	list, err := List()
	if err != nil {
		t.Skip(err)
	}
	if len(list) == 0 || !list[0].Primary || list[0].Bounds.X != 0 || list[0].Bounds.Y != 0 {
		t.Fatalf("displays %+v, want the primary one first at the origin", list)
	}
	for _, d := range list {
		t.Logf("%+v", d)
		if d.Name == "" || d.Device == "" || d.Width <= 0 || d.Bounds.W != float64(d.Width) {
			t.Errorf("%s: %+v", d.ID, d)
		}
	}
}
