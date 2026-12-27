package client

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

// touchLog records the actions of touch gestures as text.
type touchLog struct {
	g   *touchGestures
	out []string
	// oneScrolls and zoomedIn are what the view answers; hold is the wait it
	// was asked for, nil once stopped.
	oneScrolls, zoomedIn bool
	onPad                bool
	hold                 func()
	at                   time.Duration
}

func newTouchLog() *touchLog {
	l := &touchLog{}
	l.g = newTouchGestures(touchActions{
		pointer: func(at core.Point, b Buttons) { l.add("pointer %v,%v %d", at.X, at.Y, b) },
		wheel:   func(dx, dy int) { l.add("wheel %d,%d", dx, dy) },
		zoom: func(scale float64, from, to core.Point) {
			l.add("zoom %.2f %v,%v→%v,%v", scale, from.X, from.Y, to.X, to.Y)
		},
		zoomEnd:    func() { l.add("zoomEnd") },
		oneScrolls: func() bool { return l.oneScrolls },
		zoomedIn:   func() bool { return l.zoomedIn },
		onPad:      func() bool { return l.onPad },
		slide:      func(dx, dy float64) { l.add("slide %.1f,%.1f", dx, dy) },
		here:       func(b Buttons) { l.add("here %d", b) },
		buzz:       func() { l.add("buzz") },
		after: func(_ time.Duration, f func()) func() bool {
			l.hold = f
			return func() bool { l.hold = nil; return true }
		},
	})
	return l
}

func (l *touchLog) add(format string, args ...any) {
	l.out = append(l.out, fmt.Sprintf(format, args...))
}

// send sends a touch event of phase, each finger an ID and a point; a
// finger whose ID is negative is the one that changed.
func (l *touchLog) send(phase core.TouchPhase, fingers ...[3]float64) {
	e := core.TouchEvent{Phase: phase, Time: l.at}
	for _, f := range fingers {
		id, changed := int(f[0]), false
		if id < 0 {
			id, changed = -id, true
		}
		e.Touches = append(e.Touches, core.Touch{ID: id, Position: core.Point{X: core.Points(f[1]), Y: core.Points(f[2])}, Changed: changed})
	}
	l.g.handle(e)
}

func (l *touchLog) take(t *testing.T, want ...string) {
	t.Helper()
	if got := strings.Join(l.out, "; "); got != strings.Join(want, "; ") {
		t.Errorf("actions = %s\nwant      %s", got, strings.Join(want, "; "))
	}
	l.out = nil
}

func TestTouchTapClicks(t *testing.T) {
	l := newTouchLog()
	l.send(core.TouchStart, [3]float64{-1, 10, 20})
	l.send(core.TouchMove, [3]float64{-1, 12, 21})
	l.send(core.TouchEnd, [3]float64{-1, 12, 21})
	l.take(t, "pointer 10,20 0", "pointer 10,20 1", "pointer 10,20 0")

	// A second tap soon and near clicks where the first did.
	l.at = 300 * time.Millisecond
	l.send(core.TouchStart, [3]float64{-2, 20, 30})
	l.send(core.TouchEnd, [3]float64{-2, 20, 30})
	l.take(t, "pointer 10,20 0", "pointer 10,20 1", "pointer 10,20 0")

	// A third far from it clicks where it is.
	l.send(core.TouchStart, [3]float64{-3, 200, 30})
	l.send(core.TouchEnd, [3]float64{-3, 200, 30})
	l.take(t, "pointer 200,30 0", "pointer 200,30 1", "pointer 200,30 0")
}

func TestTouchDragHoldsLeftButton(t *testing.T) {
	l := newTouchLog()
	l.send(core.TouchStart, [3]float64{-1, 10, 10})
	l.send(core.TouchMove, [3]float64{-1, 30, 10})
	l.send(core.TouchMove, [3]float64{-1, 40, 15})
	// A finger going down during a drag changes nothing.
	l.send(core.TouchStart, [3]float64{1, 40, 15}, [3]float64{-2, 100, 100})
	l.send(core.TouchEnd, [3]float64{-1, 50, 15}, [3]float64{2, 100, 100})
	l.send(core.TouchEnd, [3]float64{-2, 100, 100})
	l.take(t, "pointer 10,10 0", "pointer 10,10 1", "pointer 30,10 1", "pointer 40,15 1", "pointer 50,15 0")
}

func TestTouchTwoFingerTapRightClicks(t *testing.T) {
	l := newTouchLog()
	l.send(core.TouchStart, [3]float64{-1, 10, 10})
	l.send(core.TouchStart, [3]float64{1, 10, 10}, [3]float64{-2, 30, 10})
	l.send(core.TouchEnd, [3]float64{-1, 10, 10}, [3]float64{2, 30, 10})
	l.send(core.TouchEnd, [3]float64{-2, 30, 10})
	l.take(t, "pointer 20,10 0", "pointer 20,10 2", "pointer 20,10 0")

	// Both fingers down at once are a two-finger tap too.
	l.send(core.TouchStart, [3]float64{-3, 10, 10}, [3]float64{-4, 30, 10})
	l.send(core.TouchEnd, [3]float64{-3, 10, 10}, [3]float64{-4, 30, 10})
	l.take(t, "pointer 20,10 0", "pointer 20,10 2", "pointer 20,10 0")
}

func TestTouchTwoFingersScroll(t *testing.T) {
	l := newTouchLog()
	l.send(core.TouchStart, [3]float64{-1, 100, 100})
	l.send(core.TouchStart, [3]float64{1, 100, 100}, [3]float64{-2, 150, 100})
	// Fingers moving up 50 points scroll a notch down.
	l.send(core.TouchMove, [3]float64{-1, 100, 75}, [3]float64{-2, 150, 75})
	l.send(core.TouchMove, [3]float64{-1, 100, 50}, [3]float64{-2, 150, 50})
	// Moving left scrolls right.
	l.send(core.TouchMove, [3]float64{-1, 75, 50}, [3]float64{-2, 125, 50})
	l.send(core.TouchEnd, [3]float64{-1, 75, 50}, [3]float64{2, 125, 50})
	l.send(core.TouchEnd, [3]float64{-2, 125, 50})
	// The wheel turns what is under the fingers.
	l.take(t, "pointer 125,100 0", "wheel 0,-60", "wheel 0,-60", "wheel 60,0")
}

func TestTouchPinchZooms(t *testing.T) {
	l := newTouchLog()
	l.send(core.TouchStart, [3]float64{-1, 100, 100}, [3]float64{-2, 200, 100})
	l.send(core.TouchMove, [3]float64{-1, 50, 100}, [3]float64{-2, 250, 100})
	l.send(core.TouchMove, [3]float64{-1, 60, 120}, [3]float64{-2, 260, 120})
	l.send(core.TouchCancel, [3]float64{-1, 60, 120}, [3]float64{-2, 260, 120})
	l.take(t, "zoom 2.00 150,100→150,100", "zoom 2.00 150,100→160,120", "zoomEnd")
}

func TestTouchOneFingerScrolls(t *testing.T) {
	l := newTouchLog()
	l.oneScrolls = true
	// Up scrolls down, where the finger went down.
	l.send(core.TouchStart, [3]float64{-1, 100, 100})
	l.send(core.TouchMove, [3]float64{-1, 100, 75})
	if l.hold != nil {
		t.Error("a moving finger still waits to right-click")
	}
	l.send(core.TouchMove, [3]float64{-1, 100, 50})
	l.send(core.TouchEnd, [3]float64{-1, 100, 50})
	l.take(t, "pointer 100,100 0", "wheel 0,-60", "wheel 0,-60")

	// A zoomed picture moves under the finger instead.
	l.zoomedIn = true
	l.send(core.TouchStart, [3]float64{-1, 100, 100})
	l.send(core.TouchMove, [3]float64{-1, 120, 100})
	l.send(core.TouchEnd, [3]float64{-1, 120, 100})
	l.take(t, "zoom 1.00 100,100→120,100", "zoomEnd")

	// A tap still clicks.
	l.send(core.TouchStart, [3]float64{-1, 10, 20})
	l.send(core.TouchEnd, [3]float64{-1, 10, 20})
	l.take(t, "pointer 10,20 0", "pointer 10,20 1", "pointer 10,20 0")
	if l.hold != nil {
		t.Error("a tap still waits to right-click")
	}
}

func TestTouchHoldRightClicks(t *testing.T) {
	l := newTouchLog()
	l.oneScrolls = true
	l.send(core.TouchStart, [3]float64{-1, 10, 20})
	l.hold()
	// Moving and lifting after it do nothing more.
	l.send(core.TouchMove, [3]float64{-1, 60, 20})
	l.send(core.TouchEnd, [3]float64{-1, 60, 20})
	l.take(t, "pointer 10,20 0", "pointer 10,20 2", "pointer 10,20 0")

	// A second finger ends the wait.
	l.send(core.TouchStart, [3]float64{-1, 10, 10})
	l.send(core.TouchStart, [3]float64{1, 10, 10}, [3]float64{-2, 30, 10})
	if l.hold != nil {
		t.Error("two fingers still wait to right-click")
	}
	l.send(core.TouchCancel, [3]float64{-1, 10, 10}, [3]float64{-2, 30, 10})
	l.take(t)

	// Where one finger drags, holding it waits for nothing.
	l.oneScrolls = false
	l.send(core.TouchStart, [3]float64{-1, 10, 10})
	if l.hold != nil {
		t.Error("a held finger right-clicks where one finger drags")
	}
}

func TestPlaceRectZoom(t *testing.T) {
	box := core.Size{Width: 400, Height: 200}
	// Fitted, 160x100 is 320x200 at (40, 0).
	if b := placeRect(box, 160, 100, zoomed{scale: 1}); b != fitRect(box, 160, 100) {
		t.Errorf("unzoomed = %+v, want the fitted rect", b)
	}
	// Twice as large around the view's center: 640x400 at (-120, -100).
	z := pinchZoom(zoomed{scale: 1, origin: core.Point{X: 40}}, 2, core.Point{X: 200, Y: 100}, core.Point{X: 200, Y: 100})
	if b := placeRect(box, 160, 100, z); b.Origin != (core.Point{X: -120, Y: -100}) || b.Size != (core.Size{Width: 640, Height: 400}) {
		t.Errorf("zoomed = %+v, want 640x400 at (-120,-100)", b)
	}
	// Moved past the edge, it stays over the view.
	z = pinchZoom(zoomed{scale: 1, origin: core.Point{X: 40}}, 2, core.Point{X: 200, Y: 100}, core.Point{X: 600, Y: 400})
	if b := placeRect(box, 160, 100, z); b.Origin != (core.Point{}) {
		t.Errorf("zoomed past the edge at %+v, want (0,0)", b.Origin)
	}
	// Zoomed out past the fitted size, it fits.
	z = pinchZoom(zoomed{scale: 1, origin: core.Point{X: 40}}, 0.5, core.Point{X: 200, Y: 100}, core.Point{X: 200, Y: 100})
	if b := placeRect(box, 160, 100, z); b != fitRect(box, 160, 100) {
		t.Errorf("zoomed out = %+v, want the fitted rect", b)
	}
	// A pointer maps through the zoomed picture: the view's center is the picture's.
	z = pinchZoom(zoomed{scale: 1, origin: core.Point{X: 40}}, 2, core.Point{X: 200, Y: 100}, core.Point{X: 200, Y: 100})
	if x, y, _ := mapPointer(core.Point{X: 200, Y: 100}, placeRect(box, 160, 100, z), 160, 100); x != 80 || y != 50 {
		t.Errorf("zoomed pointer = (%d,%d), want (80,50)", x, y)
	}
}

// A view that changes size keeps a zoomed picture's size and the point in its
// middle, whatever sizes it passes through, and leaves a fitted one fitted.
func TestZoomedIn(t *testing.T) {
	const pw, ph = 2560, 1440
	portrait := core.Size{Width: 390, Height: 844}
	// middle is the picture's width in points and the part of it in the middle
	// of a view of box.
	middle := func(box core.Size, z zoomed) (width, x, y float64) {
		b := placeRect(box, pw, ph, z.in(box, pw, ph))
		return float64(b.Size.Width), float64((box.Width/2 - b.Origin.X) / b.Size.Width), float64((box.Height/2 - b.Origin.Y) / b.Size.Height)
	}
	z := zoomed{scale: 4, origin: core.Point{X: -700, Y: -20}, box: portrait}
	w, x, y := middle(portrait, z)
	for _, box := range []core.Size{
		{Width: 390, Height: 508}, // the keyboard opens
		{Width: 844, Height: 390}, // or the phone turns
		{Width: 844, Height: 190}, // with the keyboard open
		{Width: 844, Height: 54},  // passing through less
		portrait,
	} {
		w2, x2, y2 := middle(box, z)
		if math.Abs(w-w2) > 0.01 || math.Abs(x-x2) > 1e-4 || math.Abs(y-y2) > 1e-4 {
			t.Errorf("in %v: %.4f,%.4f of %.2f points in the middle, want %.4f,%.4f of %.2f", box, x2, y2, w2, x, y, w)
		}
	}

	// Past maxZoom in a smaller view, a pinch goes no further, nor jumps back.
	small := core.Size{Width: 844, Height: 54}
	from := z.in(small, pw, ph)
	if from.scale <= maxZoom {
		t.Fatalf("zoomed to %v in %v, want more than %v", from.scale, small, maxZoom)
	}
	mid := core.Point{X: 422, Y: 27}
	if got := pinchZoom(from, 1.01, mid, mid).scale; got != from.scale {
		t.Errorf("a pinch out went from %v to %v", from.scale, got)
	}
	if got, want := pinchZoom(from, 0.99, mid, mid).scale, from.scale*0.99; math.Abs(got-want) > 1e-9 {
		t.Errorf("a pinch in went from %v to %v, want %v", from.scale, got, want)
	}

	// A picture zoomed to less than a wider view shows fits it, and is back
	// where it was in the old one.
	z = zoomed{scale: 1.5, origin: core.Point{X: -50, Y: 257}, box: portrait}
	landscape := core.Size{Width: 844, Height: 390}
	if got := z.in(landscape, pw, ph); got.scale != 1 {
		t.Errorf("zoomed to %v in a view the picture does not fill, want it fitted", got.scale)
	}
	if got := z.in(portrait, pw, ph); got != z {
		t.Errorf("back in the old view %+v, want %+v", got, z)
	}
	if got := (zoomed{scale: 1, box: portrait}).in(landscape, pw, ph); got.scale != 1 {
		t.Errorf("a fitted picture zoomed to %v", got.scale)
	}
}

// On a trackpad nothing happens under the finger: it all does where the
// pointer is.
func TestTouchTrackpad(t *testing.T) {
	l := newTouchLog()
	l.onPad, l.oneScrolls = true, true
	l.send(core.TouchStart, [3]float64{-1, 10, 20})
	l.send(core.TouchMove, [3]float64{-1, 12, 20})
	l.send(core.TouchEnd, [3]float64{-1, 12, 20})
	l.take(t, "here 1", "here 0")

	// A slow finger moves the pointer by less than itself, a fast one by more.
	l.send(core.TouchStart, [3]float64{-1, 10, 20})
	l.at = 100 * time.Millisecond
	l.send(core.TouchMove, [3]float64{-1, 20, 20})
	l.at = 200 * time.Millisecond
	l.send(core.TouchMove, [3]float64{-1, 30, 20})
	l.at = 210 * time.Millisecond
	l.send(core.TouchMove, [3]float64{-1, 30, 0})
	l.at = 220 * time.Millisecond
	l.send(core.TouchEnd, [3]float64{-1, 30, 0})
	l.take(t, "slide 10.0,0.0", "slide 6.2,0.0", "slide 0.0,-50.0")
	if l.hold != nil {
		t.Error("a finger that slid still waits to hold")
	}

	// Held still, it takes hold of what is under the pointer until it lifts.
	l.send(core.TouchStart, [3]float64{-1, 10, 20})
	l.hold()
	l.at = 320 * time.Millisecond
	l.send(core.TouchMove, [3]float64{-1, 20, 20})
	l.send(core.TouchEnd, [3]float64{-1, 20, 20})
	l.take(t, "here 1", "buzz", "slide 6.2,0.0", "here 0")

	// Two fingers right-click and scroll where it is, and still zoom.
	l.send(core.TouchStart, [3]float64{-1, 0, 0})
	l.send(core.TouchStart, [3]float64{1, 0, 0}, [3]float64{-2, 100, 0})
	l.send(core.TouchEnd, [3]float64{1, 0, 0}, [3]float64{-2, 100, 0})
	l.send(core.TouchEnd, [3]float64{-1, 0, 0})
	l.take(t, "here 2", "here 0")
	l.send(core.TouchStart, [3]float64{-1, 0, 0})
	l.send(core.TouchStart, [3]float64{1, 0, 0}, [3]float64{-2, 100, 0})
	l.send(core.TouchMove, [3]float64{-1, 0, 50}, [3]float64{-2, 100, 50})
	l.send(core.TouchEnd, [3]float64{-1, 0, 50}, [3]float64{-2, 100, 50})
	l.take(t, "wheel 0,120")
}
