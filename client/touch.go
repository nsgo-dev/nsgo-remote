package client

import (
	"math"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

const (
	// touchSlop is how far, in points, fingers move before they drag,
	// scroll or pinch rather than tap.
	touchSlop = 8.0
	// pinchSlop is how much two fingers' spread changes, as a ratio, before
	// they pinch rather than scroll.
	pinchSlop = 0.1
	// doubleTapTime and doubleTapDistance are how soon and how near a tap
	// follows the last one to click where it did, so the server sees a
	// double click.
	doubleTapTime     = 500 * time.Millisecond
	doubleTapDistance = 24.0
	// touchNotchPoints is how far two fingers move to scroll a wheel notch.
	touchNotchPoints = 50.0
	// holdTime is how long a still finger right-clicks after, where one
	// finger scrolls.
	holdTime = 500 * time.Millisecond
	// padSlop is touchSlop where a finger moves the pointer: small moves
	// must reach it.
	padSlop = 4.0
)

// touchState is what the fingers on the view are doing.
type touchState int

const (
	touchIdle      touchState = iota
	touchTap                  // one finger down that has not moved
	touchDrag                 // one finger holding the left button
	touchOneScroll            // one finger scrolling
	touchPan                  // one finger moving the zoomed picture
	touchSlide                // one finger moving the pointer, as on a trackpad
	touchCarry                // the same with the left button held
	touchTwo                  // two fingers down that have not moved
	touchScroll               // two fingers scrolling
	touchPinch                // two fingers zooming the view
	touchDone                 // a gesture ended; waiting for every finger to lift
)

// touchActions are what touches do to the session and the view.
type touchActions struct {
	// pointer moves the server's pointer to a point in the view with the
	// buttons held.
	pointer func(at core.Point, buttons Buttons)
	// wheel scrolls by the protocol's 120ths of a notch.
	wheel func(dx, dy int)
	// zoom zooms the view by scale since the pinch began, keeping what was
	// under from under to.
	zoom func(scale float64, from, to core.Point)
	// zoomEnd ends a pinch.
	zoomEnd func()
	// oneScrolls reports whether one finger scrolls rather than drags, and
	// zoomedIn whether a pinch zoomed the picture in.
	oneScrolls, zoomedIn func() bool
	// onPad reports whether the view is a trackpad: slide then moves the
	// pointer by points of the view, and here holds the buttons where it is.
	onPad func() bool
	slide func(dx, dy float64)
	here  func(buttons Buttons)
	// buzz tells the finger that it holds the button now.
	buzz func()
	// after runs f once d passes, unless stopped first.
	after func(d time.Duration, f func()) (stop func() bool)
}

// touchGestures turns the fingers on a view into mouse actions: a tap
// clicks, a two-finger tap right-clicks, a drag holds the left button, two
// fingers scroll and a pinch zooms the view. Where one finger scrolls, it
// moves a zoomed picture instead, and holding it still right-clicks. On a
// trackpad every action is where the pointer is: a finger moves it, a tap
// clicks there, and a finger that first held still drags.
type touchGestures struct {
	do      touchActions
	state   touchState
	fingers map[int]core.Point
	// first and second are the fingers the gesture follows; start is
	// where the first went down.
	first, second int
	start         core.Point
	// from and spread are the two fingers' centroid and distance as they
	// went down; last is the centroid scrolling has reached.
	from, last core.Point
	spread     float64
	// rest is the scroll not yet sent, in 120ths of a notch.
	restX, restY float64
	lastTap      core.Point
	lastTapAt    time.Duration
	tapped       bool
	// now is when the event being handled happened, and slidAt when the
	// pointer last moved.
	now, slidAt time.Duration
	// stopHold stops the wait for the first finger to have held still.
	stopHold func() bool
}

func newTouchGestures(do touchActions) *touchGestures {
	return &touchGestures{do: do, fingers: map[int]core.Point{}}
}

// handle follows e.
func (g *touchGestures) handle(e core.TouchEvent) {
	g.now = e.Time
	for _, t := range e.Touches {
		if _, down := g.fingers[t.ID]; down || e.Phase == core.TouchStart && t.Changed {
			g.fingers[t.ID] = t.Position
		}
	}
	switch e.Phase {
	case core.TouchStart:
		g.down(e)
	case core.TouchMove:
		g.move()
	case core.TouchEnd, core.TouchCancel:
		for _, t := range e.Touches {
			if t.Changed {
				g.up(t.ID, e.Phase == core.TouchCancel, e.Time)
				delete(g.fingers, t.ID)
			}
		}
		if len(g.fingers) == 0 {
			g.state = touchIdle
		}
	}
}

func (g *touchGestures) down(e core.TouchEvent) {
	for _, t := range e.Touches {
		if !t.Changed {
			continue
		}
		switch g.state {
		case touchIdle:
			g.state, g.first, g.start = touchTap, t.ID, t.Position
			if g.do.onPad() || g.do.oneScrolls() {
				g.stopHold = g.do.after(holdTime, g.held)
			}
		case touchTap:
			g.endHold()
			g.state, g.second = touchTwo, t.ID
			g.from = g.centroid()
			g.last, g.spread = g.from, g.distance()
		}
	}
}

func (g *touchGestures) move() {
	switch g.state {
	case touchTap:
		at := g.fingers[g.first]
		slop := touchSlop
		if g.do.onPad() {
			slop = padSlop
		}
		if dist(at, g.start) <= slop {
			return
		}
		g.endHold()
		switch {
		case g.do.onPad():
			g.state, g.last, g.slidAt = touchSlide, g.start, g.now
			g.slideTo(at)
		case !g.do.oneScrolls():
			g.state = touchDrag
			g.do.pointer(g.start, 0)
			g.do.pointer(g.start, ButtonLeft)
			g.do.pointer(at, ButtonLeft)
		case g.do.zoomedIn():
			g.state = touchPan
			g.do.zoom(1, g.start, at)
		default:
			// The wheel turns where the pointer is.
			g.state, g.last = touchOneScroll, g.start
			g.do.pointer(g.start, 0)
			g.scroll(at)
		}
	case touchOneScroll:
		g.scroll(g.fingers[g.first])
	case touchPan:
		g.do.zoom(1, g.start, g.fingers[g.first])
	case touchDrag:
		g.do.pointer(g.fingers[g.first], ButtonLeft)
	case touchSlide, touchCarry:
		g.slideTo(g.fingers[g.first])
	case touchTwo:
		c := g.centroid()
		if g.spread > 0 && math.Abs(g.distance()/g.spread-1) > pinchSlop {
			g.state = touchPinch
			g.do.zoom(g.distance()/g.spread, g.from, c)
		} else if dist(c, g.from) > touchSlop {
			// The wheel turns where the pointer is.
			g.state = touchScroll
			if !g.do.onPad() {
				g.do.pointer(g.from, 0)
			}
			g.scroll(c)
		}
	case touchScroll:
		g.scroll(g.centroid())
	case touchPinch:
		g.do.zoom(g.distance()/g.spread, g.from, g.centroid())
	}
}

func (g *touchGestures) up(id int, cancel bool, at time.Duration) {
	if id != g.first && id != g.second {
		return
	}
	g.endHold()
	switch g.state {
	case touchTap:
		if !cancel {
			g.tap(at)
		}
	case touchDrag:
		g.do.pointer(g.fingers[g.first], 0)
	case touchCarry:
		g.do.here(0)
	case touchTwo:
		if !cancel {
			g.click(g.from, ButtonRight)
		}
	case touchPinch, touchPan:
		g.do.zoomEnd()
	}
	g.state = touchDone
}

// held right-clicks under a finger that has stayed still, or takes hold of
// what is under the pointer on a trackpad.
func (g *touchGestures) held() {
	g.stopHold = nil
	if g.state != touchTap {
		return
	}
	if g.do.onPad() {
		g.state, g.last, g.slidAt = touchCarry, g.fingers[g.first], g.now
		g.do.here(ButtonLeft)
		g.do.buzz()
		return
	}
	g.click(g.start, ButtonRight)
	g.state = touchDone
}

func (g *touchGestures) endHold() {
	if g.stopHold != nil {
		g.stopHold()
		g.stopHold = nil
	}
}

// tap clicks where the finger went down, or where the last tap did when
// it follows it soon and near.
func (g *touchGestures) tap(at time.Duration) {
	p := g.start
	if g.tapped && at-g.lastTapAt < doubleTapTime && dist(p, g.lastTap) < doubleTapDistance {
		p = g.lastTap
	}
	g.click(p, ButtonLeft)
	g.lastTap, g.lastTapAt, g.tapped = p, at, true
}

func (g *touchGestures) click(at core.Point, b Buttons) {
	if g.do.onPad() {
		g.do.here(b)
		g.do.here(0)
		return
	}
	g.do.pointer(at, 0)
	g.do.pointer(at, b)
	g.do.pointer(at, 0)
}

// slideTo moves the pointer by the finger's move to at.
func (g *touchGestures) slideTo(at core.Point) {
	dx, dy := float64(at.X-g.last.X), float64(at.Y-g.last.Y)
	k := padGain(math.Hypot(dx, dy), g.now-g.slidAt)
	g.last, g.slidAt = at, g.now
	g.do.slide(dx*k, dy*k)
}

// padGain is how much farther than the finger the pointer goes for a move of
// points in d: less than it when slow, to reach a small button of a shrunken
// screen, and more when fast, to cross the screen in one go.
func padGain(points float64, d time.Duration) float64 {
	if d <= 0 {
		return 1
	}
	perMillisecond := points / (float64(d) / float64(time.Millisecond))
	return min(0.5+1.2*perMillisecond, 2.5)
}

// scroll sends the fingers' move to c as the wheel, the content following
// them as it does on a touch screen.
func (g *touchGestures) scroll(c core.Point) {
	g.restX += float64(c.X-g.last.X) * 120 / touchNotchPoints
	g.restY += float64(c.Y-g.last.Y) * 120 / touchNotchPoints
	g.last = c
	dx, dy := int(g.restX), int(g.restY)
	g.restX -= float64(dx)
	g.restY -= float64(dy)
	// Fingers moving left show what is to the right: a wheel turned right.
	if dx != 0 || dy != 0 {
		g.do.wheel(-dx, dy)
	}
}

func (g *touchGestures) centroid() core.Point {
	a, b := g.fingers[g.first], g.fingers[g.second]
	return core.Point{X: (a.X + b.X) / 2, Y: (a.Y + b.Y) / 2}
}

func (g *touchGestures) distance() float64 { return dist(g.fingers[g.first], g.fingers[g.second]) }

func dist(a, b core.Point) float64 {
	return math.Hypot(float64(a.X-b.X), float64(a.Y-b.Y))
}
