package display

import (
	"errors"
	"image"
	"sync/atomic"
	"testing"
	"time"
)

// twoMacs is a Retina display with a 1× one to its right and lower, in
// macOS's points.
var twoMacs = []Info{
	{ID: "main", Primary: true, Bounds: Rect{0, 0, 1024, 640}, Width: 2048, Height: 1280, Scale: 2},
	{ID: "side", Bounds: Rect{1024, 100, 800, 600}, Width: 800, Height: 600, Scale: 1},
}

func TestTargetOne(t *testing.T) {
	tg, err := NewTarget(twoMacs, "side")
	if err != nil {
		t.Fatal(err)
	}
	if tg.All || tg.Width != 800 || tg.Height != 600 || len(tg.Shown) != 1 || tg.Shown[0].Place != image.Rect(0, 0, 800, 600) {
		t.Fatalf("side: %+v", tg)
	}
	if x, y := tg.ToGlobal(400, 300); x != 1424 || y != 400 {
		t.Errorf("side's middle at %g,%g, want 1424,400", x, y)
	}
	if x, y, in := tg.FromGlobal(1424, 400); x != 400 || y != 300 || !in {
		t.Errorf("side's middle back at %d,%d %v", x, y, in)
	}
	// A cursor on the other display is outside, at the shown one's edge.
	if x, y, in := tg.FromGlobal(100, 100); in || x != 0 || y != 0 {
		t.Errorf("a point on main: %d,%d %v", x, y, in)
	}
	main, _ := NewTarget(twoMacs, "")
	if main.Shown[0].ID != "main" || main.Width != 2048 {
		t.Fatalf("primary: %+v", main)
	}
	if x, y := main.ToGlobal(2048, 1280); x != 1024-1e-3 || y != 640-1e-3 {
		t.Errorf("past main's corner at %g,%g, want its edge", x, y)
	}
	if _, err := NewTarget(twoMacs, "gone"); err == nil {
		t.Error("a display not listed made a target")
	}
	if _, err := NewTarget(nil, ""); err == nil {
		t.Error("no displays made a target")
	}
}

func TestTargetAll(t *testing.T) {
	tg, err := NewTarget(twoMacs, AllDisplays)
	if err != nil {
		t.Fatal(err)
	}
	// Two pixels a point, the Retina display's, over 1824×700 points.
	if !tg.All || tg.Width != 3648 || tg.Height != 1400 {
		t.Fatalf("all: %dx%d", tg.Width, tg.Height)
	}
	if tg.Shown[0].Place != image.Rect(0, 0, 2048, 1280) || tg.Shown[1].Place != image.Rect(2048, 200, 3648, 1400) {
		t.Fatalf("places: %v %v", tg.Shown[0].Place, tg.Shown[1].Place)
	}
}

func TestTargetAllFitsEncoders(t *testing.T) {
	three := []Info{
		{ID: "a", Primary: true, Bounds: Rect{0, 0, 3840, 2160}, Width: 3840, Height: 2160},
		{ID: "b", Bounds: Rect{3840, 0, 3840, 2160}, Width: 3840, Height: 2160},
		{ID: "c", Bounds: Rect{-3840, 0, 3840, 2160}, Width: 3840, Height: 2160},
	}
	tg, _ := NewTarget(three, AllDisplays)
	if tg.Width > maxSide || tg.Height > maxSide || tg.Width*tg.Height > maxArea || tg.Width%2 != 0 || tg.Height%2 != 0 {
		t.Fatalf("three 4K displays: %dx%d", tg.Width, tg.Height)
	}
	// c lies left of the primary, so it starts the picture.
	if tg.Shown[2].Place.Min.X != 0 || tg.Shown[0].Place.Min.X != tg.Shown[2].Place.Max.X {
		t.Errorf("places: %v", tg.Shown)
	}
	for _, p := range tg.Shown {
		r := p.Place
		if r.Min.X%2 != 0 || r.Min.Y%2 != 0 || r.Max.X%2 != 0 || r.Max.Y%2 != 0 {
			t.Errorf("%s at %v, off the even pixels", p.ID, r)
		}
	}
}

func TestTargetAllMapsPointer(t *testing.T) {
	tg, _ := NewTarget(twoMacs, AllDisplays)
	for _, c := range []struct {
		x, y   float64
		gx, gy float64
		id     string
	}{
		{0, 0, 0, 0, "main"},
		{1024, 640, 512, 320, "main"},
		{2048, 200, 1024, 100, "side"},
		{3647, 1399, 1823.5, 699.5, "side"},
		// The gap below main lands on main's bottom edge.
		{100, 1350, 50, 640 - 1e-3, "main"},
	} {
		i, _, _ := tg.Locate(c.x, c.y)
		if tg.Shown[i].ID != c.id {
			t.Errorf("%g,%g on %s, want %s", c.x, c.y, tg.Shown[i].ID, c.id)
		}
		if gx, gy := tg.ToGlobal(c.x, c.y); gx != c.gx || gy != c.gy {
			t.Errorf("%g,%g at %g,%g, want %g,%g", c.x, c.y, gx, gy, c.gx, c.gy)
		}
	}
	for _, c := range []struct {
		gx, gy float64
		x, y   int
		in     bool
	}{
		{512, 320, 1024, 640, true},
		{1424, 400, 2848, 800, true},
		// Above side, beside main: outside, on side's top edge.
		{1500, 50, 3000, 200, false},
	} {
		if x, y, in := tg.FromGlobal(c.gx, c.gy); x != c.x || y != c.y || in != c.in {
			t.Errorf("%g,%g at %d,%d %v, want %d,%d %v", c.gx, c.gy, x, y, in, c.x, c.y, c.in)
		}
	}
	if d, _ := tg.Display(1500, 50); d.ID != "side" {
		t.Errorf("nearest to 1500,50: %s", d.ID)
	}
	if x, y := tg.Clamp(1500, 50); x != 1500 || y != 100 {
		t.Errorf("clamped to %g,%g", x, y)
	}
}

func TestSelector(t *testing.T) {
	var lists atomic.Int64
	list := twoMacs
	var fail error
	s := NewSelector(func() ([]Info, error) { lists.Add(1); return list, fail })
	tg, err := s.Target()
	if err != nil || tg.Shown[0].ID != "main" {
		t.Fatalf("at first: %+v %v", tg, err)
	}
	s.Target()
	if lists.Load() != 1 {
		t.Errorf("listed %d times within refreshEvery", lists.Load())
	}
	id, changed := s.Shown()
	if id != "" {
		t.Errorf("shown at first: %q", id)
	}
	if err := s.Show("gone"); err == nil {
		t.Error("showed a display not listed")
	}
	select {
	case <-changed:
		t.Fatal("a refused display changed the selection")
	default:
	}
	if err := s.Show("side"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("showing another display left changed open")
	}
	if tg, _ := s.Target(); tg.Shown[0].ID != "side" {
		t.Errorf("after showing side: %+v", tg)
	}
	s.Show(AllDisplays)
	if tg, _ := s.Target(); !tg.All || len(tg.Shown) != 2 {
		t.Errorf("after showing all: %+v", tg)
	}
	// side unplugged: the target falls back to the primary display.
	s.Show("side")
	list = twoMacs[:1]
	if tg, _ := s.Target(); tg.Shown[0].ID != "main" {
		t.Errorf("after side went away: %+v", tg)
	}
	fail = errors.New("no displays")
	time.Sleep(refreshEvery)
	if _, err := s.Target(); err == nil {
		t.Error("a failed listing gave no error")
	}
}
