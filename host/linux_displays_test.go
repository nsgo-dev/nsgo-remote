//go:build linux && !android

package host

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/cursor"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/inject"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// TestLinuxDisplays adds a headless output beside the session's own and
// shows each and both: their pictures, where the pointer lands and which
// output follows a view.
func TestLinuxDisplays(t *testing.T) {
	s := linux(t)
	const name = "NSGO-REMOTE-TEST"
	hyprctl(t, "output", "create", "headless", name)
	t.Cleanup(func() { hyprctl(t, "output", "remove", name) })
	var list []display.Info
	waitFor(t, "the headless output to be listed", func() bool {
		var err error
		list, err = display.List()
		return err == nil && len(list) == 2
	})
	main, side := list[0], list[1]
	if !main.Primary || main.ID != s.id || side.ID != name {
		t.Fatalf("listed %+v, want %s first and primary, then %s", list, s.id, name)
	}
	if side.Bounds.X != main.Bounds.X+main.Bounds.W && side.Bounds.Y != main.Bounds.Y+main.Bounds.H {
		t.Errorf("the headless output at %+v is not beside %+v", side.Bounds, main.Bounds)
	}
	t.Logf("listed %+v", list)

	sel := display.NewSelector(display.List)
	_, curErr := cursor.New()
	cap := capture.NewShown(sel, func(id string, lead bool) (server.Capturer, error) {
		return capture.NewDisplay(curErr != nil, id)
	})
	inj, err := inject.NewShown(sel)
	if err != nil {
		t.Fatal(err)
	}
	pictured := func(want display.Target) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for {
			f, err := cap.Next(ctx)
			if err != nil {
				t.Fatalf("no %dx%d picture: %v", want.Width, want.Height, err)
			}
			if w, h := f.Size(); w == want.Width&^1 && h == want.Height&^1 {
				return
			}
		}
	}
	// The pointer lands at the picture's (x, y) in the compositor's
	// logical coordinates.
	lands := func(target display.Target, x, y int) {
		t.Helper()
		gx, gy := target.ToGlobal(float64(x), float64(y))
		inj.Pointer(x, y, 0)
		waitFor(t, fmt.Sprintf("the pointer at (%.0f,%.0f)", gx, gy), func() bool {
			var at struct{ X, Y float64 }
			return json.Unmarshal([]byte(hyprctl(t, "cursorpos", "-j")), &at) == nil &&
				math.Abs(at.X-gx) <= 1 && math.Abs(at.Y-gy) <= 1
		})
	}

	for _, id := range []string{name, display.AllDisplays, s.id} {
		if err := sel.Show(id); err != nil {
			t.Fatal(err)
		}
		target, err := sel.Target()
		if err != nil {
			t.Fatal(err)
		}
		pictured(target)
		for _, p := range target.Shown {
			lands(target, p.Place.Min.X+p.Place.Dx()/4, p.Place.Min.Y+p.Place.Dy()/3)
		}
		t.Logf("showing %q: %dx%d", id, target.Width, target.Height)
	}

	// Following the headless output's view leaves the session's own alone,
	// and the journal restores only what changed.
	modes, err := display.New()
	if err != nil {
		t.Fatal(err)
	}
	before, err := modes.Modes()
	if err != nil {
		t.Fatal(err)
	}
	j := display.NewJournal(filepath.Join(t.TempDir(), "journal.json"), modes)
	// A headless output has only its own mode, so it follows a view by its
	// scale.
	if err := j.FollowDisplay(name, side.Width, side.Height, 1); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the headless output to follow its mode at a scale of 1", func() bool {
		now, err := modes.Modes()
		return err == nil && now[name].Scale == 1
	})
	if m := s.mode(t); m != s.before {
		t.Errorf("following %s changed %s to %+v", name, s.id, m)
	}
	if err := j.Restore(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the headless output to be restored", func() bool {
		now, err := modes.Modes()
		return err == nil && now[name] == before[name]
	})
}
