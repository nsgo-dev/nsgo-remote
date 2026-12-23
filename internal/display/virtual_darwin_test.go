package display

import (
	"os"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

// TestMacVirtual adds a virtual display of a size no mode has in the main
// display's stead, resizes it and removes it, leaving the displays as they
// were. It changes this Mac's displays, so it runs with NSGO_REMOTE_MACOS.
func TestMacVirtual(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_MACOS") == "" {
		t.Skip("set NSGO_REMOTE_MACOS=1 to add a virtual display to this Mac")
	}
	d, err := New()
	if err != nil {
		t.Fatal(err)
	}
	mac := d.(macDisplays)
	before, err := List()
	if err != nil {
		t.Fatal(err)
	}
	main := before[0]
	if fits, err := mac.Fits(main.ID, 1334, 876, 1); err != nil || fits {
		t.Fatalf("1334x876 fits the main display: %v %v", fits, err)
	}
	if fits, err := mac.Fits(main.ID, main.Width, main.Height, main.Scale); err != nil || !fits {
		t.Fatalf("the main display's own mode does not fit it: %v %v", fits, err)
	}
	vid, err := mac.AddVirtual(main.ID, 1334, 876, 1)
	if err != nil {
		t.Fatal(err)
	}
	removed := false
	t.Cleanup(func() {
		if !removed {
			mac.RemoveVirtual(main.ID, vid)
		}
	})
	check := func(w, h int, scale float64) {
		t.Helper()
		list, err := List()
		if err != nil {
			t.Fatal(err)
		}
		i := Find(list, vid)
		if i < 0 {
			t.Fatalf("the virtual display %s is not among %+v", vid, list)
		}
		v := list[i]
		if v.Width != w || v.Height != h || v.Scale != scale {
			t.Errorf("the virtual display is %+v, want %dx%d@%g", v, w, h, scale)
		}
		t.Logf("listed %+v", list)
		// The main display mirrors the virtual one, which leads the set.
		if Find(list, main.ID) >= 0 || !v.Primary || uuid(macos.CGMainDisplayID()) != vid {
			t.Errorf("%s is listed or the virtual display is not the main one", main.ID)
		}
	}
	check(1334, 876, 1)
	if err := mac.SetVirtual(vid, 2668, 1752, 2); err != nil {
		t.Fatal(err)
	}
	check(2668, 1752, 2)
	if err := mac.RemoveVirtual(main.ID, vid); err != nil {
		t.Fatal(err)
	}
	removed = true
	deadline := time.Now().Add(5 * time.Second)
	for {
		after, err := List()
		if err == nil && Find(after, vid) < 0 && len(after) == len(before) && after[0].ID == main.ID &&
			after[0].Width == main.Width && after[0].Height == main.Height {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after removing: %+v, want %+v", after, before)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := mac.RemoveVirtual(main.ID, vid); err != nil {
		t.Errorf("removing it again: %v", err)
	}
}
