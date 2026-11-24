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
