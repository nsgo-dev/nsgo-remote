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
)

// touchState is what the fingers on the view are doing.
type touchState int

const (
	touchIdle   touchState = iota
	touchTap               // one finger down that has not moved
	touchDrag              // one finger holding the left button
	touchTwo               // two fingers down that have not moved
	touchScroll            // two fingers scrolling
	touchPinch             // two fingers zooming the view
	touchDone              // a gesture ended; waiting for every finger to lift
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
}

// touchGestures turns the fingers on a view into mouse actions: a tap
// clicks, a two-finger tap right-clicks, a drag holds the left button, two
// fingers scroll and a pinch zooms the view.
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
}

func newTouchGestures(do touchActions) *touchGestures {
	return &touchGestures{do: do, fingers: map[int]core.Point{}}
}

// handle follows e.
func (g *touchGestures) handle(e core.TouchEvent) {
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
		case touchTap:
			g.state, g.second = touchTwo, t.ID
			g.from = g.centroid()
			g.last, g.spread = g.from, g.distance()
		}
	}
}

func (g *touchGestures) move() {
	switch g.state {
	case touchTap:
		if dist(g.fingers[g.first], g.start) > touchSlop {
			g.state = touchDrag
			g.do.pointer(g.start, 0)
			g.do.pointer(g.start, ButtonLeft)
			g.do.pointer(g.fingers[g.first], ButtonLeft)
		}
	case touchDrag:
		g.do.pointer(g.fingers[g.first], ButtonLeft)
	case touchTwo:
		c := g.centroid()
		if g.spread > 0 && math.Abs(g.distance()/g.spread-1) > pinchSlop {
			g.state = touchPinch
			g.do.zoom(g.distance()/g.spread, g.from, c)
		} else if dist(c, g.from) > touchSlop {
			g.state = touchScroll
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
	switch g.state {
	case touchTap:
		if !cancel {
			g.tap(at)
		}
	case touchDrag:
		g.do.pointer(g.fingers[g.first], 0)
	case touchTwo:
		if !cancel {
			g.click(g.from, ButtonRight)
		}
	case touchPinch:
		g.do.zoomEnd()
	}
	g.state = touchDone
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
	g.do.pointer(at, 0)
	g.do.pointer(at, b)
	g.do.pointer(at, 0)
}

// scroll sends the centroid's move to c as the wheel, the content
// following the fingers as it does on a touch screen.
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
