package display

import (
	"testing"

	"github.com/oneo-me/nsgo-remote/internal/macos"
)

// TestMacModes reads the displays' modes without changing them; following
// is checked by the server program's macOS test.
func TestMacModes(t *testing.T) {
	d, err := New()
	if err != nil {
		t.Fatal(err)
	}
	modes, err := d.Modes()
	if err != nil {
		t.Fatal(err)
	}
	if len(modes) == 0 {
		t.Fatal("no display has a mode")
	}
	main := uuid(macos.CGMainDisplayID())
	cur, ok := modes[main]
	if !ok {
		t.Fatalf("the main display %s is not among %v", main, modes)
	}
	refs := usableModes(macos.CGMainDisplayID())
	defer refs.release()
	hidpi := 0
	for _, m := range refs.modes {
		if m.Scale > 1 {
			hidpi++
		}
	}
	t.Logf("%s is %+v, of %d modes, %d HiDPI", main, cur, len(refs.modes), hidpi)
	if i := Closest(refs.modes, cur, cur.Width, cur.Height, cur.Scale); i < 0 || refs.modes[i] != cur {
		t.Errorf("the current mode %+v is not the closest to itself among the usable modes", cur)
	}
	if cur.Scale > 1 && hidpi == 0 {
		t.Error("a HiDPI display lists no HiDPI modes")
	}
}
