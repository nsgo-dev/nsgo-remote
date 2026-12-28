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
	// holdTime is how long a finger stays still before it holds what is under
	// it, where one finger scrolls or moves the pointer.
	holdTime = 500 * time.Millisecond
	// padSlop is touchSlop where a finger moves the pointer: small moves
	// must reach it.
	padSlop = 4.0
	// mainRatio is how much farther a finger moves along one axis than the
	// other to mean it alone.
	mainRatio = 2.0
	// edgeSlack is how far a finger goes on, in points, once the picture it
	// moves is at its edge, before it scrolls, so that a move to the edge
	// does not.
	edgeSlack = 24.0
	// Fingers that lift within flickRest of their last move, at flickSpeed
	// points a second or more over the last flickSpan, keep moving what they
	// moved. It slows by glideDecay a second, as an iOS scroll view does, down
	// to glideSpeed.
	flickRest  = 50 * time.Millisecond
	flickSpan  = 80 * time.Millisecond
	flickSpeed = 100.0
	glideSpeed = 15.0
	glideDecay = 2.0
	// A finger that drags within dragEdge points of the view's edge has a
	// larger picture come in from there, by up to dragEdgeSpeed a second.
	dragEdge      = 48.0
	dragEdgeSpeed = 700.0
	// maxFrame is the longest a frame counts for, as after the app stalled.
	maxFrame = 50 * time.Millisecond
)

// touchState is what the fingers on the view are doing.
type touchState int

const (
	touchIdle   touchState = iota
	touchTap               // one finger down that has not moved
	touchHeld              // one finger that stayed still and has yet to move or lift
	touchDrag              // one finger holding the left button
	touchOne               // one finger moving the picture, or scrolling
	touchSlide             // one finger moving the pointer, as on a trackpad
	touchCarry             // the same with the left button held
	touchTwo               // two fingers down that have not moved
	touchScroll            // two fingers scrolling
	touchPinch             // two fingers zooming the view
	touchDone              // a gesture ended; waiting for every finger to lift
)

// touchMode is what one finger does.
type touchMode int

const (
	modeDrag   touchMode = iota // drags with the left button
	modeScroll                  // scrolls and moves the picture
	modePad                     // moves the pointer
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
	// move moves a picture larger than the view, by as much of dx and dy as
	// it has left before its edges, and returns the rest. With try, it only
	// says.
	move func(dx, dy float64, try bool) (restX, restY float64)
	// room is the size of the part of the view that shows the picture.
	room func() core.Size
	// mode is what one finger does, for the gesture that starts.
	mode func() touchMode
	// On a trackpad, slide moves the pointer by points of the view, and here
	// holds the buttons where it is.
	slide func(dx, dy float64)
	here  func(buttons Buttons)
	// buzz tells the finger that it holds what is under it now.
	buzz func()
	// after runs f once d passes, unless stopped first.
	after func(d time.Duration, f func()) (stop func() bool)
}

// touchGestures turns the fingers on a view into mouse actions: a tap
// clicks, a two-finger tap right-clicks, a drag holds the left button, two
// fingers scroll and a pinch zooms the view.
//
// Where one finger scrolls, it moves a picture larger than the view first,
// each way as far as that goes, and scrolls from there; two always scroll. A
// finger that held still drags as it moves and right-clicks as it lifts. On a
// trackpad every action is where the pointer is: a finger moves it, a tap
// clicks there, and a finger that first held still drags. In both, what a
// flick moves goes on by itself until it slows down or a finger touches.
type touchGestures struct {
	do      touchActions
	state   touchState
	mode    touchMode
	fingers map[int]core.Point
	// first and second are the fingers the gesture follows; start is
	// where the first went down.
	first, second int
	start         core.Point
	// from and spread are the two fingers' centroid and distance as they
	// went down; last is where scrolling, sliding or moving has reached.
	from, last core.Point
	spread     float64
	// x and y are what one finger does along each axis, and pointed whether
	// the pointer is where the wheel is to turn.
	x, y    touchAxis
	pointed bool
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
	// path is where the fingers that scroll or move the picture were lately.
	path []touchSample
	// glideX and glideY are how fast, in points a second, the last flick
	// still moves what it moved. caught says the gesture's first finger
	// stopped one, so it is no tap.
	glideX, glideY float64
	caught         bool
	frameAt        time.Time
}

// touchSample is where the fingers were at a time.
type touchSample struct {
	at   core.Point
	time time.Duration
}

// axisDoes is what one finger moves along an axis.
type axisDoes int

const (
	axisMoves   axisDoes = iota // the picture, and the wheel past its edge
	axisPicture                 // the picture alone
	axisWheel                   // the wheel
	axisNone                    // nothing
)

// touchAxis is one finger's move along an axis; over is how far it went since
// the picture reached its edge.
type touchAxis struct {
	does axisDoes
	over float64
}

// asks is what of a finger's move d goes to the picture.
func (a *touchAxis) asks(d float64) float64 {
	if a.does == axisMoves || a.does == axisPicture {
		return d
	}
	return 0
}

// scrolls is what of a finger's move d goes to the wheel, once the picture
// has left rest of it.
func (a *touchAxis) scrolls(d, rest float64) float64 {
	switch a.does {
	case axisWheel:
		return d
	case axisMoves:
		if rest != d {
			a.over = 0
		}
		a.over += rest
		if past := math.Abs(a.over) - edgeSlack; past > 0 {
			// It scrolls until it lifts, also back.
			a.does = axisWheel
			return math.Copysign(past, a.over)
		}
	}
	return 0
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
	glided := g.stopGlide()
	for _, t := range e.Touches {
		if !t.Changed {
			continue
		}
		switch g.state {
		case touchIdle:
			g.state, g.first, g.start = touchTap, t.ID, t.Position
			g.mode, g.caught, g.pointed, g.path = g.do.mode(), glided, false, g.path[:0]
			if g.mode != modeDrag && !g.caught {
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
		if g.mode == modePad {
			slop = padSlop
		}
		if dist(at, g.start) <= slop {
			return
		}
		g.endHold()
		switch g.mode {
		case modePad:
			g.state, g.last, g.slidAt = touchSlide, g.start, g.now
			g.slideTo(at)
		case modeDrag:
			g.drag(at)
		default:
			g.state, g.last = touchOne, g.start
			g.chooseAxes(at)
			g.moveOne(at)
		}
	case touchHeld:
		// It drags from where it went down, not from where the hold took.
		if at := g.fingers[g.first]; dist(at, g.last) > touchSlop {
			g.drag(at)
		}
	case touchOne:
		g.moveOne(g.fingers[g.first])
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
			g.state, g.start = touchScroll, g.from
			g.scrollTo(c)
		}
	case touchScroll:
		g.scrollTo(g.centroid())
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
		if !cancel && !g.caught {
			g.tap(at)
		}
	case touchHeld:
		if !cancel {
			g.click(g.start, ButtonRight)
		}
	case touchDrag:
		g.do.pointer(g.fingers[g.first], 0)
	case touchCarry:
		g.do.here(0)
	case touchTwo:
		if !cancel && !g.caught {
			g.click(g.from, ButtonRight)
		}
	case touchOne, touchScroll:
		if !cancel {
			g.flick(at)
		}
	case touchPinch:
		g.do.zoomEnd()
	}
	g.state = touchDone
}

// held takes hold of what is under a finger that has stayed still, or on a
// trackpad under the pointer.
func (g *touchGestures) held() {
	g.stopHold = nil
	if g.state != touchTap {
		return
	}
	g.last = g.fingers[g.first]
	if g.mode == modePad {
		g.state, g.slidAt = touchCarry, g.now
		g.do.here(ButtonLeft)
	} else {
		g.state = touchHeld
	}
	g.do.buzz()
}

func (g *touchGestures) endHold() {
	if g.stopHold != nil {
		g.stopHold()
		g.stopHold = nil
	}
}

// drag presses the left button where the finger went down and moves to at.
func (g *touchGestures) drag(at core.Point) {
	g.state = touchDrag
	g.do.pointer(g.start, 0)
	g.do.pointer(g.start, ButtonLeft)
	g.do.pointer(at, ButtonLeft)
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
	if g.mode == modePad {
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

// chooseAxes says what one finger that sets out to at moves along each axis:
// the picture where it has more to show that way, else the wheel. Drifting
// from the way it means never scrolls, and moves the picture only along with
// it.
func (g *touchGestures) chooseAxes(at core.Point) {
	dx, dy := float64(at.X-g.start.X), float64(at.Y-g.start.Y)
	restX, restY := g.do.move(dx, dy, true)
	g.x, g.y = touchAxis{}, touchAxis{}
	if restX == dx {
		g.x.does = axisWheel
	}
	if restY == dy {
		g.y.does = axisWheel
	}
	drift := func(main, other *touchAxis) {
		if main.does == axisWheel {
			other.does = axisNone
		} else {
			other.does = axisPicture
		}
	}
	switch {
	case math.Abs(dy) >= mainRatio*math.Abs(dx):
		drift(&g.y, &g.x)
	case math.Abs(dx) >= mainRatio*math.Abs(dy):
		drift(&g.x, &g.y)
	}
}

// moveOne moves the picture by one finger's move to at, or scrolls.
func (g *touchGestures) moveOne(at core.Point) {
	dx, dy := float64(at.X-g.last.X), float64(at.Y-g.last.Y)
	g.last = at
	g.sample(at)
	askX, askY := g.x.asks(dx), g.y.asks(dy)
	restX, restY := g.do.move(askX, askY, false)
	g.scroll(g.x.scrolls(dx, restX), g.y.scrolls(dy, restY))
}

// scrollTo scrolls by two fingers' move to c.
func (g *touchGestures) scrollTo(c core.Point) {
	dx, dy := float64(c.X-g.last.X), float64(c.Y-g.last.Y)
	g.last = c
	g.sample(c)
	g.x.does, g.y.does = axisWheel, axisWheel
	g.scroll(dx, dy)
}

// scroll sends fingers' move by dx and dy as the wheel, the content following
// them as it does on a touch screen.
func (g *touchGestures) scroll(dx, dy float64) {
	if dx == 0 && dy == 0 {
		return
	}
	if !g.pointed && g.mode != modePad {
		// The wheel turns where the pointer is.
		g.do.pointer(g.start, 0)
	}
	g.pointed = true
	g.restX += dx * 120 / touchNotchPoints
	g.restY += dy * 120 / touchNotchPoints
	x, y := int(g.restX), int(g.restY)
	g.restX -= float64(x)
	g.restY -= float64(y)
	// Fingers moving left show what is to the right: a wheel turned right.
	if x != 0 || y != 0 {
		g.do.wheel(-x, y)
	}
}

// sample notes where the fingers are now.
func (g *touchGestures) sample(at core.Point) {
	g.path = append(g.path, touchSample{at, g.now})
	old := 0
	for old < len(g.path)-2 && g.now-g.path[old].time > flickSpan {
		old++
	}
	g.path = append(g.path[:0], g.path[old:]...)
}

// flick has what the fingers moved go on at the speed they lift with.
func (g *touchGestures) flick(at time.Duration) {
	n := len(g.path)
	if g.mode == modeDrag || n < 2 || at-g.path[n-1].time > flickRest {
		return
	}
	from, to := g.path[0], g.path[n-1]
	d := (to.time - from.time).Seconds()
	if d <= 0 {
		return
	}
	vx, vy := float64(to.at.X-from.at.X)/d, float64(to.at.Y-from.at.Y)/d
	if g.x.does == axisNone {
		vx = 0
	}
	if g.y.does == axisNone {
		vy = 0
	}
	if math.Hypot(vx, vy) >= flickSpeed {
		g.glideX, g.glideY = vx, vy
	}
}

// stopGlide stops what a flick still moves and reports whether one did.
func (g *touchGestures) stopGlide() bool {
	glided := g.glideX != 0 || g.glideY != 0
	g.glideX, g.glideY = 0, 0
	return glided
}

// frame moves, by the time since the last frame, what a flick left moving and
// the picture under a drag at the view's edge.
func (g *touchGestures) frame(now time.Time) {
	d := min(now.Sub(g.frameAt), maxFrame).Seconds()
	g.frameAt = now
	if d <= 0 {
		return
	}
	if g.state == touchDrag && g.mode == modeScroll {
		g.dragEdges(d)
	}
	if g.glideX == 0 && g.glideY == 0 {
		return
	}
	k := math.Exp(-glideDecay * d)
	dx, dy := g.glideX*(1-k)/glideDecay, g.glideY*(1-k)/glideDecay
	g.glideX, g.glideY = g.glideX*k, g.glideY*k
	askX, askY := g.x.asks(dx), g.y.asks(dy)
	restX, restY := g.do.move(askX, askY, false)
	// The picture stops at its edge: only a finger scrolls past it.
	if askX != 0 && restX != 0 {
		g.glideX = 0
	}
	if askY != 0 && restY != 0 {
		g.glideY = 0
	}
	g.scroll(dx-askX, dy-askY)
	if math.Hypot(g.glideX, g.glideY) < glideSpeed {
		g.stopGlide()
	}
}

// dragEdges brings in, over d seconds, more of the picture where a finger
// drags to the view's edge, what it drags staying under it.
func (g *touchGestures) dragEdges(d float64) {
	at, room := g.fingers[g.first], g.do.room()
	dx := edgePull(at.X, g.start.X, room.Width) * d
	dy := edgePull(at.Y, g.start.Y, room.Height) * d
	if dx == 0 && dy == 0 {
		return
	}
	if restX, restY := g.do.move(dx, dy, false); restX != dx || restY != dy {
		g.do.pointer(at, ButtonLeft)
	}
}

// edgePull is how fast, in points a second, a picture moves for a finger at at
// of length that began to drag at start: only toward the edge it went to.
func edgePull(at, start, length core.Points) float64 {
	zone := min(dragEdge, length/4)
	if zone <= 0 {
		return 0
	}
	pull := func(depth core.Points) float64 {
		in := min(float64(depth/zone), 1)
		return in * in * dragEdgeSpeed
	}
	switch {
	case at < zone && at < start:
		return pull(zone - at)
	case at > length-zone && at > start:
		return -pull(at - (length - zone))
	}
	return 0
}

func (g *touchGestures) centroid() core.Point {
	a, b := g.fingers[g.first], g.fingers[g.second]
	return core.Point{X: (a.X + b.X) / 2, Y: (a.Y + b.Y) / 2}
}

func (g *touchGestures) distance() float64 { return dist(g.fingers[g.first], g.fingers[g.second]) }

func dist(a, b core.Point) float64 {
	return math.Hypot(float64(a.X-b.X), float64(a.Y-b.Y))
}
