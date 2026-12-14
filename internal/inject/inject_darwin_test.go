package inject

import (
	"testing"
	"time"

	"github.com/oneo-me/nsgo-remote/internal/macos"
)

// TestMacKeys checks that a Mac takes every key of a full PC or Mac
// keyboard, all but Power and F21 to F24, which it has no codes for.
func TestMacKeys(t *testing.T) {
	missing := map[Usage]bool{KeyPower: true, KeyF21: true, KeyF22: true, KeyF23: true, KeyF24: true}
	for u := KeyA; u <= KeyF24; u++ {
		if _, ok := macKeys[u]; !ok && !missing[u] {
			t.Errorf("usage %#x has no Mac key", u)
		}
	}
	for u := KeyLeftCtrl; u <= KeyRightGUI; u++ {
		if _, ok := macKeys[u]; !ok {
			t.Errorf("modifier %#x has no Mac key", u)
		}
	}
	seen := map[uint16]Usage{}
	shared := map[Usage]bool{KeyNonUSHash: true, KeyPrintScreen: true, KeyScrollLock: true, KeyPause: true, KeyLang1: true}
	for u, code := range macKeys {
		if other, ok := seen[code]; ok && !shared[u] && !shared[other] {
			t.Errorf("usages %#x and %#x are both Mac key %#x", u, other, code)
		}
		seen[code] = u
	}
}

func TestClicks(t *testing.T) {
	c := clicks{interval: 500 * time.Millisecond}
	at, now := macos.Point{X: 100, Y: 100}, time.Now()
	press := func(button int, at macos.Point, after time.Duration) int {
		now = now.Add(after)
		n := c.count(button, true, at, now)
		if up := c.count(button, false, at, now); up != n {
			t.Errorf("the release counts %d, its press %d", up, n)
		}
		return n
	}
	for i, step := range []struct {
		button int
		at     macos.Point
		after  time.Duration
		want   int
	}{
		{0, at, 0, 1},
		{0, at, 200 * time.Millisecond, 2},
		{0, macos.Point{X: 102, Y: 101}, 200 * time.Millisecond, 3},
		{0, at, 600 * time.Millisecond, 1},
		{1, at, 100 * time.Millisecond, 1},
		{0, at, 100 * time.Millisecond, 1},
		{0, macos.Point{X: 120, Y: 100}, 100 * time.Millisecond, 1},
	} {
		if n := press(step.button, step.at, step.after); n != step.want {
			t.Errorf("press %d counts %d, want %d", i, n, step.want)
		}
	}
}

func TestMacLoad(t *testing.T) {
	if err := load(); err != nil {
		t.Fatalf("load() failed: %v", err)
	}
}

func TestPointerDelta(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prev    macos.Point
		next    macos.Point
		hasPrev bool
		wantDX  int64
		wantDY  int64
	}{
		{"first", macos.Point{}, macos.Point{X: 100, Y: 200}, false, 0, 0},
		{"move", macos.Point{X: 100, Y: 200}, macos.Point{X: 112, Y: 195}, true, 12, -5},
		{"retina_half_pt", macos.Point{X: 100, Y: 100}, macos.Point{X: 100.5, Y: 99.5}, true, 1, -1},
		{"stationary", macos.Point{X: 50, Y: 60}, macos.Point{X: 50, Y: 60}, true, 0, 0},
	} {
		dx, dy := pointerDelta(tc.prev, tc.next, tc.hasPrev)
		if dx != tc.wantDX || dy != tc.wantDY {
			t.Errorf("%s: pointerDelta = (%d,%d), want (%d,%d)", tc.name, dx, dy, tc.wantDX, tc.wantDY)
		}
	}
}
