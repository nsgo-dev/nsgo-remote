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
