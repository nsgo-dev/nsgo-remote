package display

import "testing"

// mac is a Retina laptop's modes, its HiDPI ones at scale 2 beside the same
// pixels at scale 1.
var mac = []Mode{
	{Width: 3024, Height: 1964, Scale: 2, Refresh: 120},
	{Width: 3024, Height: 1964, Scale: 1, Refresh: 120},
	{Width: 2880, Height: 1800, Scale: 2, Refresh: 120},
	{Width: 2880, Height: 1800, Scale: 1, Refresh: 120},
	{Width: 2560, Height: 1664, Scale: 2, Refresh: 120},
	{Width: 2048, Height: 1330, Scale: 2, Refresh: 120},
	{Width: 1800, Height: 1169, Scale: 1, Refresh: 120},
	{Width: 1512, Height: 982, Scale: 1, Refresh: 120},
	{Width: 1920, Height: 1080, Scale: 1, Refresh: 60},
	{Width: 1920, Height: 1080, Scale: 1, Refresh: 120},
	{Width: 1280, Height: 720, Scale: 1, Refresh: 120},
	{Width: 1024, Height: 768, Scale: 1, Refresh: 120},
}

func TestClosest(t *testing.T) {
	cur := mac[0]
	for _, c := range []struct {
		name          string
		width, height int
		scale         float64
		want          Mode
	}{
		{"exact HiDPI", 2880, 1800, 2, mac[2]},
		{"exact at scale 1", 2880, 1800, 1, mac[3]},
		{"no scale prefers current", 3024, 1964, 0, mac[0]},
		{"nearest size", 2900, 1810, 2, mac[2]},
		{"aspect over area", 1600, 900, 1, Mode{Width: 1920, Height: 1080, Scale: 1, Refresh: 120}},
		{"4:3", 1000, 760, 1, mac[11]},
		{"size before scale", 1920, 1080, 2, Mode{Width: 1920, Height: 1080, Scale: 1, Refresh: 120}},
		{"scale breaks a near tie", 1900, 1240, 2, mac[5]},
		{"larger than any", 6000, 3900, 2, mac[0]},
	} {
		i := Closest(mac, cur, c.width, c.height, c.scale)
		if i < 0 || mac[i] != c.want {
			t.Errorf("%s: Closest(%dx%d@%g) = %d, want %+v", c.name, c.width, c.height, c.scale, i, c.want)
			if i >= 0 {
				t.Logf("got %+v", mac[i])
			}
		}
	}
}

func TestClosestKeepsCurrent(t *testing.T) {
	modes := []Mode{
		{Width: 1920, Height: 1080, Scale: 1, Refresh: 144},
		{Width: 1920, Height: 1080, Scale: 1, Refresh: 60},
	}
	if i := Closest(modes, modes[1], 1920, 1080, 1); i != 1 {
		t.Errorf("Closest = %d, want the current mode 1", i)
	}
	if i := Closest(modes, Mode{Width: 800, Height: 600}, 1920, 1080, 1); i != 0 {
		t.Errorf("Closest = %d, want the higher refresh rate 0", i)
	}
}

func TestClosestNone(t *testing.T) {
	if i := Closest(nil, Mode{}, 1920, 1080, 1); i != -1 {
		t.Errorf("Closest without modes = %d, want -1", i)
	}
	if i := Closest(mac, mac[0], 0, 1080, 1); i != -1 {
		t.Errorf("Closest of an empty view = %d, want -1", i)
	}
}

// qemuModes are the modes of QEMU's standard display, with the scales Mutter
// supports for each.
var qemuModes = []struct {
	width, height int
	refresh       float64
	scales        []float64
}{
	{2560, 1080, 50, []float64{1, 1.25, 1.3333333730697632, 1.6666666269302368, 2, 2.5, 2.6666667461395264}},
	{2048, 1152, 60, []float64{1, 1.3333333730697632, 2}},
	{1920, 1440, 60, []float64{1, 1.25, 1.3333333730697632, 1.5, 1.6666666269302368, 2, 2.5, 2.6666667461395264}},
	{1920, 1200, 59.885, []float64{1, 1.25, 1.3333333730697632, 1.5, 1.6666666269302368, 2}},
	{1920, 1080, 60, []float64{1, 1.25, 1.3333333730697632, 1.5, 1.6666666269302368, 2}},
	{1920, 1080, 50, []float64{1, 1.25, 1.3333333730697632, 1.5, 1.6666666269302368, 2}},
	{1856, 1392, 59.995, []float64{1, 1.3333333730697632, 2}},
	{1792, 1344, 60, []float64{1, 1.3333333730697632, 1.75, 2, 2.3333332538604736}},
	{1680, 1050, 59.954, []float64{1, 1.25, 1.5, 1.6666666269302368, 1.75, 2}},
	{1600, 1200, 60, []float64{1, 1.25, 1.3333333730697632, 1.6666666269302368, 2}},
	{1440, 900, 59.887, []float64{1, 1.25, 1.3333333730697632, 1.5, 1.6666666269302368}},
	{1400, 1050, 59.978, []float64{1, 1.25, 1.6666666269302368, 1.75}},
	{1360, 768, 60.015, []float64{1, 1.3333333730697632}},
	{1280, 1024, 60.02, []float64{1, 1.3333333730697632}},
	{1280, 960, 60, []float64{1, 1.25, 1.3333333730697632, 1.6666666269302368}},
	{1280, 800, 74.994, []float64{1, 1.25, 1.3333333730697632}},
	{1280, 768, 59.87, []float64{1, 1.3333333730697632}},
	{1024, 768, 60.004, []float64{1, 1.3333333730697632}},
	{800, 600, 60.317, []float64{1}},
}

// TestClosestAt follows a Retina client's windows with a display whose scale
// stays, as on Windows, KDE and X11.
func TestClosestAt(t *testing.T) {
	for _, c := range []struct {
		width, height         int
		client, display       float64
		wantWidth, wantHeight int
	}{
		{2000, 1300, 2, 1, 1024, 768},
		{2400, 1500, 2, 1, 1280, 800},
		{3000, 1880, 2, 1, 1440, 900},
		{3400, 2120, 2, 1, 1680, 1050},
		{2000, 1300, 2, 2, 1920, 1200},
		{1280, 800, 1, 1.5, 1920, 1200},
		{1280, 800, 1, 1, 1280, 800},
		{1280, 800, 0, 1.5, 1280, 800},
	} {
		var modes []Mode
		for _, m := range qemuModes {
			modes = append(modes, Mode{Width: m.width, Height: m.height, Scale: c.display, Refresh: m.refresh})
		}
		i := ClosestAt(modes, modes[1], c.width, c.height, c.client, c.display)
		if i < 0 || modes[i].Width != c.wantWidth || modes[i].Height != c.wantHeight {
			t.Errorf("a %dx%d@%g view on a display at %g follows mode %d, want %dx%d", c.width, c.height, c.client, c.display, i, c.wantWidth, c.wantHeight)
		}
	}
}

func TestScaledTarget(t *testing.T) {
	cases := []struct {
		name         string
		w, h         int
		clientScale  float64
		displayScale float64
		wantW, wantH int
	}{
		// 2x Retina client (1280x720pt -> 2560x1440px) against display scales.
		{"2x_client_100%_display", 2560, 1440, 2.0, 1.0, 1280, 720},
		{"2x_client_125%_display", 2560, 1440, 2.0, 1.25, 1600, 900},
		{"2x_client_150%_display", 2560, 1440, 2.0, 1.5, 1920, 1080},
		{"2x_client_200%_display", 2560, 1440, 2.0, 2.0, 2560, 1440},

		// 1x client (1280x720px) against display scales.
		{"1x_client_100%_display", 1280, 720, 1.0, 1.0, 1280, 720},
		{"1x_client_125%_display", 1280, 720, 1.0, 1.25, 1600, 900},
		{"1x_client_150%_display", 1280, 720, 1.0, 1.5, 1920, 1080},
		{"1x_client_200%_display", 1280, 720, 1.0, 2.0, 2560, 1440},

		// Non-positive scales leave dimensions unchanged.
		{"zero_client_scale", 1920, 1080, 0, 1.0, 1920, 1080},
		{"zero_display_scale", 1920, 1080, 2.0, 0, 1920, 1080},

		// Tiny dimensions clamp to at least 1x1.
		{"clamp_min_1", 1, 1, 4.0, 1.0, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotW, gotH := scaledTarget(tc.w, tc.h, tc.clientScale, tc.displayScale)
			if gotW != tc.wantW || gotH != tc.wantH {
				t.Errorf("scaledTarget(%d,%d, %g, %g) = (%d,%d), want (%d,%d)",
					tc.w, tc.h, tc.clientScale, tc.displayScale, gotW, gotH, tc.wantW, tc.wantH)
			}
		})
	}
}
