package client

import (
	"image"
	"math"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo/core"
)

// resizeSettleDelay is how long the view's physical size and scale stay
// steady before View sends them to the server.
const resizeSettleDelay = 250 * time.Millisecond

// wheelNotchPoints is the points per wheel notch NSGo's WheelEvent.Delta
// reports, scaled to the protocol's 120ths of a notch.
const wheelNotchPoints = 100.0

// maxZoom is how far a pinch zooms the picture in, or twice as far as it
// opens where that is more.
const maxZoom = 5.0

const (
	// fillUnder is the part of the view that a fitted picture covers less of
	// where View.Fill opens it larger.
	fillUnder = 0.75
	// tapMargin is how far, in points, the place last tapped stays from the
	// edges of what View.Covered leaves of the view.
	tapMargin = 48.0
	// leap is how far, in points, the picture moves at once before it is seen
	// to go there, in leapTime.
	leap     = 40.0
	leapTime = 250 * time.Millisecond
)

// Hooks for measuring the picture's cost in tests: drawnHook, when set,
// hears each new picture handed to the platform to draw, and noGPU draws
// through core.Image alone.
var (
	drawnHook func(*Session)
	noGPU     bool
)

// View draws a session's picture and cursor and sends input and settled
// view sizes back to the server. Where NSGo has a GPU, it draws the picture
// from its decoder's NV12 planes in a gpu.View, and elsewhere, or when the
// GPU or the decoder cannot, as RGBA through core.Image. Children draw
// above the picture and cursor. Files and folders dropped on it go to the server's drop folder, and the
// clipboard follows the server's while the session syncs it.
// Touches are the mouse: a tap clicks, a two-finger tap right-clicks, a
// drag holds the left button, two fingers scroll and a pinch zooms the
// picture, which a pinch back out restores; OneFingerScrolls and Trackpad
// change what one finger does. A new view size restores it too where the
// server's display may follow it; in a session that keeps the display or one
// that cannot control, the picture stays, and so do its size and the point in
// the view's middle, as a keyboard opens or a phone turns. When the
// server hides its cursor after a press, as a game turning its camera does,
// the view locks the pointer and sends its motion until the cursor shows
// again, Escape is pressed or the view loses the focus.
type View struct {
	Session *Session
	// PictureScale, when set, scales the picture's size relative to the view
	// by requesting a correspondingly smaller or larger server resolution.
	// Values <= 0 or nil default to 1.
	PictureScale func() float64
	// DisplaySize, when set, names the size the server's display is asked for
	// from the view's, in points, in place of PictureScale: such as twice as
	// many pixels as the points the desktop is to have, at a scale of 2,
	// whatever the device's own. A size without a width or height leaves it to
	// PictureScale.
	DisplaySize func(view core.Size) DisplaySize
	// InvertScroll, when set and returning true, negates mouse wheel deltas
	// sent to the server.
	InvertScroll func() bool
	// DisplayFollows, when set, says in place of the session's KeepDisplay
	// whether the server's display follows the view, by PictureScale. It may
	// change while the session lasts: the display then gets its own mode back,
	// or follows, at once.
	DisplayFollows func() bool
	// Covered, when set, is how much of the view's bottom something covers,
	// such as a software keyboard and the bar over it. What it covers changes
	// neither the size the server's display follows nor the picture's: the
	// picture only moves, to keep the place last tapped in sight above, and
	// back as the cover goes. A view that is made smaller instead has a new
	// size.
	Covered func() core.Points
	// Fill, when set and returning true, opens a picture whose shape would
	// leave much of the view empty, as a monitor's does on a phone held
	// upright, as large as fills the view, to be moved about. A pinch in still
	// shows all of it.
	Fill func() bool
	// OneFingerScrolls, when set and returning true, makes touches act as on
	// a phone rather than hold the left button: one finger scrolls, and moves
	// a picture larger than the view first, each way until its edge; two
	// always scroll; and what a flick moves goes on by itself. A finger that
	// held still, felt as a buzz, drags with the left button as it moves,
	// bringing in the rest of a larger picture at the view's edges, and
	// right-clicks as it lifts.
	OneFingerScrolls func() bool
	// Trackpad, when set and returning true, makes the view a trackpad for
	// fingers, whatever OneFingerScrolls says: one moves the server's pointer
	// from where it is, a tap clicks there, one that first held still drags,
	// and two scroll, on by themselves after a flick, or right-click there. A
	// zoomed picture follows the pointer. It may change at any time; a gesture
	// ends as it began.
	Trackpad func() bool
	// ReadOnly, when set and returning true, puts the view in read-only mode,
	// suppressing input, file drops, pointer lock, local cursor hiding, and
	// Resize sends while keeping remote rendering and touch pinch-to-zoom.
	// When the session is controllable, changes are synced with
	// Session.SetReadOnly.
	ReadOnly func() bool
	// Shortcuts are keys in OnKey's form, such as "ctrl+alt+shift+s", that
	// the view leaves to the app's key bindings and menu rather than send
	// to the server.
	Shortcuts []string
	Style     core.Style
	Class     string
	Children  []core.Node
	TestID    string
}

type frameRef struct {
	img     *image.RGBA
	version uint64
}

type localCursorState struct {
	active bool
	pos    core.Point
}

// padPointer is where fingers on a trackpad have the pointer, in pixels of
// the picture, for as long as the server's word on it may be older.
type padPointer struct {
	active bool
	x, y   float64
}

const (
	// padLead is how long after its last move the pointer of a trackpad is
	// taken from the server again.
	padLead = time.Second
	// padMargin is the part of the view, from each edge, that a zoomed
	// picture keeps the pointer out of.
	padMargin = 0.2
	// padCursor is the height, in points, a trackpad's cursor has at least:
	// a shrunken screen's own could hardly be seen.
	padCursor = 20.0
)

func sameCursorAppearance(a, b cursorSnapshot) bool {
	return a.visible == b.visible &&
		a.hidden == b.hidden &&
		a.img == b.img &&
		a.version == b.version &&
		a.width == b.width &&
		a.height == b.height &&
		a.hotX == b.hotX &&
		a.hotY == b.hotY
}

// Render implements core.Node.
func (v View) Render(cx *core.Scope) core.Node {
	s := v.Session
	box := core.NewSignal(cx, core.Size{})
	frame := core.NewSignal(cx, frameRef{})
	// size is the picture's size in pixels, however it is drawn.
	size := core.NewSignal(cx, image.Point{})
	onGPU := core.NewSignal(cx, s != nil && cx.Env().SupportsGPU() && !s.frames.refusedNV12() && !noGPU)
	cursor := core.NewSignal(cx, cursorSnapshot{})
	localCursor := core.NewSignal(cx, localCursorState{})
	hideLocalCursor := core.NewSignal(cx, false)
	pad := core.NewSignal(cx, padPointer{})
	// zoom is how far a pinch zoomed the picture in, in the view of that
	// time; zoomNow is what it is in the view of now.
	zoom := core.NewSignal(cx, zoomed{})
	cover := core.NewSignal(cx, covering{})
	// slip is how far the picture is still from where it goes.
	slip := core.NewSignal(cx, core.Point{})
	var ref core.Ref

	var (
		buttons      Buttons
		lastPX       int
		lastPY       int
		hasLastPos   bool
		pinchFrom    zoomed
		heldKeys     = map[uint16]struct{}{}
		lastCursorSq uint64
		stopFrame    func()
		stopResize   func() bool
		stopped      bool
		rel          relativePointer
		unlockRel    func()
		frameTime    time.Time
		padMoved     time.Time
		tapped       *picturePoint
		slide        slipping
		touches      *touchGestures
	)

	var lastAsk DisplaySize
	if s != nil {
		if s.sendsSize() {
			lastAsk = DisplaySize{s.cfg.Width, s.cfg.Height, s.cfg.Scale}
		}
		if s.HasAudio() {
			playAudio(cx, s)
		}
	}

	isReadOnly := func(tracked bool) bool {
		if s == nil {
			return false
		}
		if !s.CanControl() {
			return true
		}
		if v.ReadOnly != nil {
			var ro bool
			if tracked {
				ro = v.ReadOnly()
			} else {
				ro = core.Untracked(cx, v.ReadOnly)
			}
			if ro {
				return true
			}
		}
		return s.ReadOnly()
	}

	endRelative := func() {
		if !rel.locked {
			return
		}
		rel.unlock()
		if unlockRel != nil {
			unlock := unlockRel
			unlockRel = nil
			unlock()
		}
	}

	// followRelative starts and ends relative mode as the server's cursor
	// hides and shows.
	followRelative := func(c cursorSnapshot) {
		if isReadOnly(false) {
			endRelative()
			return
		}
		select {
		case <-s.Done():
			endRelative()
			return
		default:
		}
		if rel.locked {
			if !c.hidden {
				endRelative()
			}
			return
		}
		available := s.CanPointerDelta() && cx.Env().CanLockPointer() && ref.HoldsFocus()
		if rel.shouldLock(frameTime, c, buttons != 0, available) {
			if localCursor.GetUntracked().active {
				cursor.Set(c)
				localCursor.Set(localCursorState{})
			}
			unlockRel = ref.LockPointer()
			rel.lock()
		}
	}

	picSize := func(tracked bool) (int, int) {
		if tracked {
			p := size.Get()
			return p.X, p.Y
		}
		p := size.GetUntracked()
		return p.X, p.Y
	}

	// openedAt is how the picture opens in the view.
	openedAt := func(box core.Size) zoomed {
		pw, ph := picSize(true)
		return opened(box, pw, ph, v.Fill != nil && v.Fill())
	}

	// zoomTracked is what the picture is zoomed to in the view of now.
	zoomTracked := func() zoomed {
		b := box.Get()
		z := zoom.Get()
		if c := cover.Get(); c.moved {
			z = c.zoom
		}
		if z.scale == 0 {
			return openedAt(b)
		}
		pw, ph := picSize(true)
		return z.in(b, pw, ph)
	}
	zoomNow := func() zoomed { return core.Untracked(cx, zoomTracked) }

	// room is the part of the view nothing covers.
	room := func() core.Size {
		b := box.Get()
		if c := cover.Get(); c.points > 0 {
			b.Height = max(b.Height-c.points, 1)
		}
		return b
	}

	// goal is where the picture goes in the view, and placed where it is.
	goal := func() core.Bounds {
		pw, ph := picSize(true)
		b, r, c := box.Get(), room(), cover.Get()
		if c.points <= 0 || c.moved {
			return placeRect(b, r, pw, ph, zoomTracked())
		}
		return liftOver(placeRect(b, b, pw, ph, zoomTracked()), b, r, c.tapped)
	}
	placedTracked := func() core.Bounds {
		b, d := goal(), slip.Get()
		b.Origin.X += d.X
		b.Origin.Y += d.Y
		return b
	}
	placed := func(tracked bool) core.Bounds {
		if tracked {
			return placedTracked()
		}
		return core.Untracked(cx, placedTracked)
	}

	// setZoom zooms the picture, while something covers the view only until
	// it goes unless the user did.
	setZoom := func(z zoomed) {
		if c := cover.GetUntracked(); c.points > 0 {
			c.moved, c.zoom = true, z
			cover.Set(c)
			return
		}
		zoom.Set(z)
	}
	resetZoom := func() {
		zoom.Set(zoomed{})
		if c := cover.GetUntracked(); c.moved {
			c.moved = false
			cover.Set(c)
		}
	}

	// slipping has the picture seen to go from where it is to where change
	// puts it.
	slipTo := func(d time.Duration, change func()) {
		from := placed(false)
		change()
		to := core.Untracked(cx, goal)
		if from.Size != to.Size || from.Size.Width <= 0 {
			slide = slipping{}
			slip.Set(core.Point{})
			return
		}
		slide = slipping{from: core.Point{X: from.Origin.X - to.Origin.X, Y: from.Origin.Y - to.Origin.Y}, length: d}
		slip.Set(slide.from)
	}

	sendPointer := func(pos core.Point) {
		if s == nil {
			return
		}
		if rel.locked {
			// The locked pointer stays put; only its buttons change, so the
			// server's pointer stays where the game warped it.
			_ = s.PointerDelta(0, 0, buttons)
			return
		}
		pw, ph := picSize(false)
		px, py, ok := mapPointer(pos, placed(false), pw, ph)
		if !ok {
			return
		}
		lastPX, lastPY, hasLastPos = px, py, true
		if buttons != 0 {
			tapped = &picturePoint{float64(px) / float64(pw), float64(py) / float64(ph)}
		}
		if v.Trackpad != nil {
			// A trackpad goes on from here.
			pad.Set(padPointer{active: true, x: float64(px), y: float64(py)})
			padMoved = frameTime
		}
		_ = s.Pointer(px, py, buttons)
	}

	// padAt starts a trackpad's action where the pointer is.
	padAt := func() padPointer {
		p := pad.GetUntracked()
		if !p.active && s != nil {
			c := s.frames.cursor()
			p = padPointer{active: true, x: float64(c.x), y: float64(c.y)}
		}
		padMoved = frameTime
		return p
	}

	padSend := func(p padPointer) {
		pad.Set(p)
		lastPX, lastPY, hasLastPos = int(p.x), int(p.y), true
		if pw, ph := picSize(false); buttons != 0 && pw > 0 && ph > 0 {
			tapped = &picturePoint{p.x / float64(pw), p.y / float64(ph)}
		}
		_ = s.Pointer(lastPX, lastPY, buttons)
	}

	padSlide := func(dx, dy float64) {
		pw, ph := picSize(false)
		pic := core.Untracked(cx, goal)
		if s == nil || pw <= 0 || ph <= 0 || pic.Size.Width <= 0 || pic.Size.Height <= 0 {
			return
		}
		p := padAt()
		p.x = min(max(p.x+dx/float64(pic.Size.Width)*float64(pw), 0), float64(pw-1))
		p.y = min(max(p.y+dy/float64(pic.Size.Height)*float64(ph), 0), float64(ph-1))
		if r := core.Untracked(cx, room); larger(pic, r) {
			z := zoomNow()
			z.origin = keepInView(r, pic, padPoint(pic, pw, ph, p))
			if to := z.origin; dist(to, pic.Origin) > leap {
				slipTo(leapTime, func() { setZoom(z) })
			} else if to != pic.Origin {
				setZoom(z)
			}
		}
		padSend(p)
	}

	// padStart brings the pointer to the middle of what the view shows as it
	// becomes a trackpad, unless it is in sight.
	padStart := func() {
		pw, ph := picSize(false)
		if s == nil || pw <= 0 || ph <= 0 || isReadOnly(false) {
			return
		}
		pic, r := core.Untracked(cx, goal), core.Untracked(cx, room)
		p := padAt()
		if at := padPoint(pic, pw, ph, p); at.X >= 0 && at.Y >= 0 && at.X < r.Width && at.Y < r.Height {
			return
		}
		if x, y, ok := mapPointer(core.Point{X: r.Width / 2, Y: r.Height / 2}, pic, pw, ph); ok {
			p.x, p.y = float64(x), float64(y)
			padSend(p)
		}
	}

	syncModifiers := func(mods core.Modifiers, skipUsage uint16) {
		if s == nil {
			return
		}
		families := [4]struct {
			left, right uint16
			active      bool
		}{
			{0xe0, 0xe4, mods.Control},
			{0xe1, 0xe5, mods.Shift},
			{0xe2, 0xe6, mods.Alt},
			{0xe3, 0xe7, mods.Platform},
		}
		for _, f := range families {
			if skipUsage == f.left || skipUsage == f.right || f.active {
				continue
			}
			if _, ok := heldKeys[f.left]; ok {
				delete(heldKeys, f.left)
				_ = s.Key(f.left, false)
			}
			if _, ok := heldKeys[f.right]; ok {
				delete(heldKeys, f.right)
				_ = s.Key(f.right, false)
			}
		}
		for _, f := range families {
			if skipUsage == f.left || skipUsage == f.right || !f.active {
				continue
			}
			_, leftHeld := heldKeys[f.left]
			_, rightHeld := heldKeys[f.right]
			if !leftHeld && !rightHeld {
				heldKeys[f.left] = struct{}{}
				_ = s.Key(f.left, true)
			}
		}
	}

	releaseAll := func() {
		if s == nil {
			return
		}
		for u := range heldKeys {
			_ = s.Key(u, false)
			delete(heldKeys, u)
		}
		switch {
		case buttons != 0 && rel.locked:
			buttons = 0
			_ = s.PointerDelta(0, 0, 0)
		case buttons != 0 && hasLastPos:
			buttons = 0
			_ = s.Pointer(lastPX, lastPY, 0)
		default:
			buttons = 0
		}
		endRelative()
	}

	tick := func(t time.Time) {
		if s == nil {
			return
		}
		if !onGPU.GetUntracked() {
			if img, changed := s.frames.present(); changed {
				frame.Set(frameRef{img: img, version: frame.GetUntracked().version + 1})
				if drawnHook != nil {
					drawnHook(s)
				}
				if p := img.Rect.Size(); p != size.GetUntracked() {
					size.Set(p)
				}
			}
		}
		ro := isReadOnly(false)
		curCursor := cursor.GetUntracked()
		if c := s.frames.cursor(); c.seq != lastCursorSq {
			lastCursorSq = c.seq
			if ro || !localCursor.GetUntracked().active || !sameCursorAppearance(curCursor, c) {
				cursor.Set(c)
			}
			curCursor = c
		}
		if ro && localCursor.GetUntracked().active {
			cursor.Set(curCursor)
			localCursor.Set(localCursorState{})
		}
		if pad.GetUntracked().active && buttons == 0 && t.Sub(padMoved) > padLead {
			cursor.Set(curCursor)
			pad.Set(padPointer{})
		}
		pw, ph := picSize(false)
		wantHide := !ro && curCursor.visible && curCursor.img != nil && pw > 0 && ph > 0
		if hideLocalCursor.GetUntracked() != wantHide {
			hideLocalCursor.Set(wantHide)
		}
		followRelative(curCursor)
	}

	if s != nil {
		syncClipboard(cx, s)
		if isDesktopOS(cx.Env().OS()) {
			cx.Post(func() {
				if !stopped {
					ref.Focus()
				}
			})
		}

		var loop func(time.Time)
		loop = func(t time.Time) {
			if stopped {
				return
			}
			frameTime = t
			tick(t)
			touches.frame(t)
			if slip.GetUntracked() != (core.Point{}) {
				slip.Set(slide.at(t))
			}
			stopFrame = cx.RequestAnimationFrame(loop)
		}
		stopFrame = cx.RequestAnimationFrame(loop)

		var (
			lastBox      core.Size
			lastZoomBox  core.Size
			hasBox       bool
			hasZoomBox   bool
			lastPicScale float64
			lastWant     DisplaySize
		)
		cx.Effect(func() {
			sz := box.Get()
			if s.CanControl() && v.ReadOnly != nil {
				wantRO := v.ReadOnly()
				if wantRO && !s.ReadOnly() {
					releaseAll()
					if localCursor.GetUntracked().active {
						cursor.Set(s.frames.cursor())
						localCursor.Set(localCursorState{})
					}
					hideLocalCursor.Set(false)
					_ = s.SetReadOnly(true)
				} else if !wantRO && s.ReadOnly() {
					_ = s.SetReadOnly(false)
				}
			}
			ro := isReadOnly(false)
			switched := false
			if v.DisplayFollows != nil {
				if keep := !v.DisplayFollows(); !ro && keep != s.keepsDisplay() {
					switched = s.SetKeepDisplay(keep) == nil
				}
			}
			if switched {
				lastAsk = DisplaySize{}
				resetZoom()
			}
			// The display follows the view to another picture; otherwise the
			// picture stays, and zoomNow what was zoomed to.
			follows := s.sendsSize()
			if sz.Width > 0 && sz.Height > 0 && (!hasZoomBox || sz != lastZoomBox) {
				lastZoomBox, hasZoomBox = sz, true
				if follows {
					resetZoom()
				}
			}
			if ro || !follows {
				if stopResize != nil {
					stopResize()
					stopResize = nil
				}
				return
			}
			pixelRatio := float64(cx.Env().PixelRatio())
			picScale := effectivePictureScale(v.PictureScale)
			want := askedSize(sz, pixelRatio, v.PictureScale, v.DisplaySize)
			if want.Width <= 0 || want.Height <= 0 {
				return
			}
			boxChanged := !hasBox || sz != lastBox
			askChanged := hasBox && (picScale != lastPicScale || v.DisplaySize != nil && want != lastWant)
			lastBox, hasBox, lastPicScale, lastWant = sz, true, picScale, want

			if stopResize != nil {
				stopResize()
				stopResize = nil
			}
			if want == lastAsk {
				return
			}
			resetZoom()
			if switched || askChanged && !boxChanged {
				if stopped || isReadOnly(false) {
					return
				}
				lastAsk = want
				_ = s.ResizeDisplay(want)
				return
			}
			stopResize = cx.AfterFunc(resizeSettleDelay, func() {
				stopResize = nil
				if stopped || isReadOnly(false) {
					return
				}
				if want == lastAsk {
					return
				}
				lastAsk = want
				_ = s.ResizeDisplay(want)
			})
		})
	}

	cx.Cleanup(func() {
		stopped = true
		endRelative()
		if stopFrame != nil {
			stopFrame()
			stopFrame = nil
		}
		if stopResize != nil {
			stopResize()
			stopResize = nil
		}
		if s != nil {
			s.frames.detach()
		}
		frame.Set(frameRef{})
	})

	touches = newTouchGestures(touchActions{
		pointer: func(at core.Point, b Buttons) {
			if isReadOnly(false) {
				return
			}
			buttons = b
			sendPointer(at)
		},
		wheel: func(dx, dy int) {
			if isReadOnly(false) {
				return
			}
			if s != nil {
				_ = s.Wheel(dx, dy)
			}
		},
		zoom: func(scale float64, from, to core.Point) {
			if pinchFrom.scale == 0 {
				pinchFrom = zoomNow()
				pinchFrom.origin = core.Untracked(cx, goal).Origin
			}
			most := max(maxZoom, 2*core.Untracked(cx, func() zoomed { return openedAt(pinchFrom.box) }).scale)
			setZoom(pinchZoom(pinchFrom, scale, most, from, to))
		},
		zoomEnd: func() {
			pinchFrom = zoomed{}
			if z := zoomNow(); z.scale > 1 {
				// Keep the picture where the view shows it.
				z.origin = core.Untracked(cx, goal).Origin
				setZoom(z)
			}
		},
		move: func(dx, dy float64, try bool) (restX, restY float64) {
			pic, r := core.Untracked(cx, goal), core.Untracked(cx, room)
			var to core.Point
			to.X, restX = moveIn(pic.Origin.X, pic.Size.Width, r.Width, dx)
			to.Y, restY = moveIn(pic.Origin.Y, pic.Size.Height, r.Height, dy)
			if !try && to != pic.Origin {
				z := zoomNow()
				z.origin = to
				setZoom(z)
			}
			return restX, restY
		},
		room: func() core.Size { return core.Untracked(cx, room) },
		mode: func() touchMode {
			switch {
			case v.Trackpad != nil && core.Untracked(cx, v.Trackpad) && !isReadOnly(false):
				return modePad
			case v.OneFingerScrolls != nil && core.Untracked(cx, v.OneFingerScrolls):
				return modeScroll
			}
			return modeDrag
		},
		slide: padSlide,
		here: func(b Buttons) {
			buttons = b
			if s != nil {
				padSend(padAt())
			}
		},
		buzz:  func() { cx.PlayHaptic(core.HapticMedium) },
		after: cx.AfterFunc,
	})
	if v.Trackpad != nil {
		was, first := false, true
		cx.Effect(func() {
			on := v.Trackpad()
			cx.Untrack(func() {
				touches.stopGlide()
				if on && !was && !first {
					padStart()
				}
			})
			was, first = on, false
		})
	}
	if v.Covered != nil {
		cx.Effect(func() {
			points := max(v.Covered(), 0)
			cx.Untrack(func() {
				c := cover.GetUntracked()
				if points == c.points {
					return
				}
				slipTo(cx.Env().KeyboardDuration(), func() {
					if points == 0 {
						cover.Set(covering{})
						if c.moved {
							zoom.Set(c.zoom)
						}
						return
					}
					c.points, c.tapped = points, tapped
					cover.Set(c)
				})
			})
		})
	}

	baseStyle := v.Style
	if baseStyle.Overflow == 0 {
		baseStyle.Overflow = core.Hidden
	}
	if baseStyle.Background == 0 {
		baseStyle.Background = core.RGB(0x000000)
	}

	picture := core.Image{
		SourceFunc: func() core.ImageSource {
			f := frame.Get()
			if f.img == nil {
				return core.ImageSource{}
			}
			return core.ImageSource{Pixels: f.img, Version: f.version}
		},
		ResizeMode: core.Stretch,
		StyleFunc: func() core.Style {
			b := placed(true)
			return core.Style{
				Position: core.Absolute,
				Left:     core.Pt(b.Origin.X),
				Top:      core.Pt(b.Origin.Y),
				Width:    core.Pt(b.Size.Width),
				Height:   core.Pt(b.Size.Height),
			}
		},
		ElementsHidden: true,
	}

	var pictureNode core.Node = picture
	if s != nil {
		pictureNode = core.Dynamic(func(cx *core.Scope) core.Node {
			if !onGPU.Get() {
				return picture
			}
			testID := ""
			if v.TestID != "" {
				testID = v.TestID + "-gpu"
			}
			return gpuPicture{
				session:    s,
				placed:     func() core.Bounds { return placed(false) },
				box:        box.GetUntracked,
				background: baseStyle.Background,
				sized: func(w, h int) {
					if p := (image.Point{X: w, Y: h}); p != size.GetUntracked() {
						size.Set(p)
					}
				},
				failed: func() { onGPU.Set(false) },
				testID: testID,
			}
		})
	}

	cursorTestID := ""
	if v.TestID != "" {
		cursorTestID = v.TestID + "-cursor"
	}
	cursorImg := core.Image{
		TestID: cursorTestID,
		SourceFunc: func() core.ImageSource {
			c := cursor.Get()
			if !c.visible || c.img == nil {
				return core.ImageSource{}
			}
			return core.ImageSource{Pixels: c.img, Version: c.version}
		},
		ResizeMode: core.Stretch,
		StyleFunc: func() core.Style {
			c := cursor.Get()
			pw, ph := picSize(true)
			if !c.visible || c.img == nil || pw <= 0 || ph <= 0 {
				return core.Style{Position: core.Absolute, Width: core.Pt(0), Height: core.Pt(0)}
			}
			var cb core.Bounds
			pic := placed(true)
			if lc := localCursor.Get(); lc.active {
				cb = cursorBoundsAt(pic, pw, ph, c, lc.pos)
			} else if v.Trackpad != nil && v.Trackpad() {
				p := pad.Get()
				if !p.active {
					p = padPointer{x: float64(c.x), y: float64(c.y)}
				}
				cb = atLeastHigh(cursorBoundsAt(pic, pw, ph, c, padPoint(pic, pw, ph, p)), c, padCursor)
			} else {
				cb = cursorBounds(pic, pw, ph, c)
			}
			return core.Style{
				Position: core.Absolute,
				Left:     core.Pt(cb.Origin.X),
				Top:      core.Pt(cb.Origin.Y),
				Width:    core.Pt(cb.Size.Width),
				Height:   core.Pt(cb.Size.Height),
			}
		},
		ElementsHidden: true,
	}

	surface := core.View{
		PointerEvents: core.PointerEventsNone,
		Style: core.Style{
			Position: core.Absolute,
			Top:      core.Pt(0),
			Left:     core.Pt(0),
			Right:    core.Pt(0),
			Bottom:   core.Pt(0),
		},
		Children: []core.Node{pictureNode, cursorImg},
	}

	children := make([]core.Node, 0, 1+len(v.Children))
	children = append(children, surface)
	children = append(children, v.Children...)

	var onTouch func(core.TouchEvent)
	if cx.Env().OS() != core.OSMacOS {
		onTouch = func(e core.TouchEvent) {
			if s == nil {
				return
			}
			os := cx.Env().OS()
			if os == core.OSWindows || os == core.OSLinux {
				var ok bool
				if e, ok = filterDesktopTouches(e); !ok {
					return
				}
			}
			// iPhones and iPads give views no keys, so a touch leaves the
			// focus, and the software keyboard, where they are.
			if !isReadOnly(false) && e.Phase == core.TouchStart && os != core.OSIOS {
				ref.Focus()
			}
			touches.handle(e)
		}
	}

	var onFileDrop func(uris []string)
	if s != nil && s.CanControl() && s.files != nil && s.caps.Has(wire.CapFiles) {
		onFileDrop = func(uris []string) {
			if !isReadOnly(false) {
				dropFiles(s, uris)
			}
		}
	}

	return core.View{
		Ref:   &ref,
		Class: v.Class,
		StyleFunc: func() core.Style {
			st := baseStyle
			if hideLocalCursor.Get() {
				st.Cursor = core.CursorNone
			}
			return st
		},
		Focusable: func() bool { return true },
		Children:  children,
		TestID:    v.TestID,
		OnLayout: func(b core.Bounds) {
			box.Set(b.Size)
		},
		OnMouseDown: func(e core.MouseButtonEvent) {
			if isReadOnly(false) {
				return
			}
			ref.Focus()
			syncModifiers(e.Modifiers, 0)
			if s != nil {
				rel.press(s.frames.cursor().seq)
			}
			if !rel.locked {
				localCursor.Set(localCursorState{active: true, pos: e.Position})
			}
			buttons |= mouseButton(e.Button)
			sendPointer(e.Position)
		},
		OnMouseUp: func(e core.MouseButtonEvent) {
			if isReadOnly(false) {
				return
			}
			syncModifiers(e.Modifiers, 0)
			if !rel.locked {
				localCursor.Set(localCursorState{active: true, pos: e.Position})
			}
			buttons &^= mouseButton(e.Button)
			sendPointer(e.Position)
		},
		OnMouseMove: func(e core.MouseEvent) {
			if isReadOnly(false) {
				return
			}
			syncModifiers(e.Modifiers, 0)
			if !rel.locked {
				localCursor.Set(localCursorState{active: true, pos: e.Position})
				sendPointer(e.Position)
			}
		},
		OnMouseLeave: func(core.MouseEvent) {
			if localCursor.GetUntracked().active {
				if s != nil {
					cursor.Set(s.frames.cursor())
				}
				localCursor.Set(localCursorState{})
			}
		},
		OnPointerDelta: func(dx, dy float64) {
			if s == nil || !rel.locked || isReadOnly(false) {
				return
			}
			unit := motionPixelsPerUnit(cx.Env().OS(), float64(cx.Env().PixelRatio()))
			if x, y := rel.delta(dx, dy, unit); x != 0 || y != 0 {
				_ = s.PointerDelta(x, y, buttons)
			}
		},
		OnPointerUnlock: func() {
			// Escape, the window's focus or the platform ended the lock.
			unlockRel = nil
			rel.unlock()
		},
		OnWheel: func(e core.WheelEvent) bool {
			if s == nil || isReadOnly(false) {
				return false
			}
			syncModifiers(e.Modifiers, 0)
			dx, dy := wheelDelta(e.Delta)
			if v.InvertScroll != nil && core.Untracked(cx, v.InvertScroll) {
				dx, dy = -dx, -dy
			}
			if dx != 0 || dy != 0 {
				_ = s.Wheel(dx, dy)
			}
			return true
		},
		OnTouch: onTouch,
		OnKeyDown: func(e core.KeyEvent) bool {
			if s == nil || isReadOnly(false) || isShortcut(e, v.Shortcuts, cx.Env().AppleKeys()) {
				return false
			}
			if usage := hidUsage(e); usage != 0 {
				syncModifiers(e.Modifiers, usage)
				heldKeys[usage] = struct{}{}
				_ = s.Key(usage, true)
				return true
			}
			if text := typedText(e); text != "" {
				_ = s.Text(text)
				return true
			}
			return false
		},
		OnKeyUp: func(e core.KeyEvent) {
			if s == nil || isReadOnly(false) {
				return
			}
			// A key left to the app or released already never went down there.
			if usage := hidUsage(e); usage != 0 {
				if _, held := heldKeys[usage]; held {
					delete(heldKeys, usage)
					_ = s.Key(usage, false)
				}
			}
			syncModifiers(e.Modifiers, 0)
		},
		OnBlur:     releaseAll,
		OnFileDrop: onFileDrop,
	}
}

// isShortcut reports whether e presses one of shortcuts, "mod" being
// Command where apple and Control elsewhere, on any keyboard layout.
func isShortcut(e core.KeyEvent, shortcuts []string, apple bool) bool {
	if len(shortcuts) == 0 {
		return false
	}
	pressed := e.Shortcut()
	if pressed == "" {
		return false
	}
	us := ""
	if e.Key = usKeyName(e); e.Key != "" {
		us = e.Shortcut()
	}
	for _, k := range shortcuts {
		if k = core.NormalizeShortcut(k, apple); k != "" && (k == pressed || k == us) {
			return true
		}
	}
	return false
}

// effectivePictureScale returns fn() when positive and finite, otherwise 1.
func effectivePictureScale(fn func() float64) float64 {
	if fn == nil {
		return 1
	}
	if s := fn(); s > 0 && !math.IsNaN(s) && !math.IsInf(s, 0) {
		return s
	}
	return 1
}

// requestedViewSize converts a view's logical size, pixel ratio and picture
// scale into the wire.View dimensions and scale.
func requestedViewSize(sz core.Size, pixelRatio, picScale float64) (w, h int, scale float64) {
	if pixelRatio <= 0 {
		pixelRatio = 1
	}
	if picScale <= 0 || math.IsNaN(picScale) || math.IsInf(picScale, 0) {
		picScale = 1
	}
	if sz.Width <= 0 || sz.Height <= 0 {
		return 0, 0, pixelRatio
	}
	w = max(1, int(math.Round(float64(sz.Width)*pixelRatio/picScale)))
	h = max(1, int(math.Round(float64(sz.Height)*pixelRatio/picScale)))
	return w, h, pixelRatio
}

// askedSize is what a view of sz points asks the server's display for: what
// named says, else its own pixels by picScale.
func askedSize(sz core.Size, pixelRatio float64, picScale func() float64, named func(core.Size) DisplaySize) DisplaySize {
	if named != nil && sz.Width > 0 && sz.Height > 0 {
		if d := named(sz); d.Width > 0 && d.Height > 0 {
			return d
		}
	}
	w, h, scale := requestedViewSize(sz, pixelRatio, effectivePictureScale(picScale))
	return DisplaySize{Width: w, Height: h, Scale: scale}
}

// fitRect fits a picture of picW×picH pixels into box preserving its aspect
// ratio, centered with bars on the extra axis.
func fitRect(box core.Size, picW, picH int) core.Bounds {
	bw, bh := float64(box.Width), float64(box.Height)
	if picW <= 0 || picH <= 0 || bw <= 0 || bh <= 0 {
		return core.Bounds{}
	}
	pw, ph := float64(picW), float64(picH)
	scale := math.Min(bw/pw, bh/ph)
	w, h := pw*scale, ph*scale
	return core.Bounds{
		Origin: core.Point{X: core.Points((bw - w) / 2), Y: core.Points((bh - h) / 2)},
		Size:   core.Size{Width: core.Points(w), Height: core.Points(h)},
	}
}

// zoomed is how far the picture is zoomed in, from the size that fits the
// view, and where its top-left corner is in the view, whose size is box. The
// zero one is as the picture opens.
type zoomed struct {
	scale  float64
	origin core.Point
	box    core.Size
}

// in is z, made in a view of z.box, as a view of box shows it: the picture
// keeps its size and the point in the view's middle, or fits a view it does
// not fill. z itself says what the user zoomed to, so the sizes a view passes
// through as it turns lose nothing.
func (z zoomed) in(box core.Size, picW, picH int) zoomed {
	if z.scale <= 1 || z.box == box {
		return zoomed{scale: z.scale, origin: z.origin, box: box}
	}
	was, fit := placeRect(z.box, z.box, picW, picH, z), fitRect(box, picW, picH)
	if was.Size.Width <= 0 || fit.Size.Width <= 0 || was.Size.Width <= fit.Size.Width {
		return zoomed{scale: 1, box: box}
	}
	return zoomed{scale: float64(was.Size.Width / fit.Size.Width), box: box, origin: core.Point{
		X: was.Origin.X + (box.Width-z.box.Width)/2,
		Y: was.Origin.Y + (box.Height-z.box.Height)/2,
	}}
}

// opened is how a picture of picW×picH pixels opens in box: fitted, or with
// fill, where that leaves much of box empty, as large as fills it.
func opened(box core.Size, picW, picH int, fill bool) zoomed {
	z := zoomed{scale: 1, box: box}
	fit := fitRect(box, picW, picH).Size
	if !fill || fit.Width <= 0 || fit.Height <= 0 {
		return z
	}
	x, y := float64(box.Width/fit.Width), float64(box.Height/fit.Height)
	if x*y <= 1/fillUnder {
		return z
	}
	z.scale = max(x, y)
	z.origin = core.Point{
		X: (box.Width - fit.Width*core.Points(z.scale)) / 2,
		Y: (box.Height - fit.Height*core.Points(z.scale)) / 2,
	}
	return z
}

// covering is what covers the view's bottom: how much of it, the place last
// tapped as it came, and, once the user moved the picture since, how it is
// zoomed.
type covering struct {
	points core.Points
	tapped *picturePoint
	moved  bool
	zoom   zoomed
}

// picturePoint is a place in the picture, as parts of its width and height.
type picturePoint struct{ x, y float64 }

// liftOver moves a picture placed at pic in box, of which only room is not
// covered, by as little as brings tapped, or else what is in box's middle, in
// sight. One that fits room is in its middle.
func liftOver(pic core.Bounds, box, room core.Size, tapped *picturePoint) core.Bounds {
	if pic.Size.Height <= room.Height {
		pic.Origin.Y = (room.Height - pic.Size.Height) / 2
		return pic
	}
	at := box.Height / 2
	if tapped != nil {
		at = pic.Origin.Y + pic.Size.Height*core.Points(tapped.y)
	}
	margin := min(tapMargin, room.Height/3)
	y := pic.Origin.Y - max(at-(room.Height-margin), 0) + max(margin-at, 0)
	pic.Origin.Y = min(max(y, room.Height-pic.Size.Height), 0)
	return pic
}

// slipping is a picture's way from where it was shown to where it goes, by how
// far that is, slowing down over length from the first frame.
type slipping struct {
	from   core.Point
	start  time.Time
	length time.Duration
}

func (p *slipping) at(now time.Time) core.Point {
	if p.start.IsZero() {
		p.start = now
	}
	left := 1 - float64(now.Sub(p.start))/float64(max(p.length, 1))
	if left <= 0 {
		return core.Point{}
	}
	k := core.Points(left * left * left)
	return core.Point{X: p.from.X * k, Y: p.from.Y * k}
}

// larger reports whether a picture placed at pic has more to show than room
// does.
func larger(pic core.Bounds, room core.Size) bool {
	return pic.Size.Width > room.Width || pic.Size.Height > room.Height
}

// moveIn moves a picture at o, of size along an axis, by d in a view of length,
// no farther than its edges, and returns what of d is left.
func moveIn(o, size, length core.Points, d float64) (to core.Points, rest float64) {
	to = min(max(o+core.Points(d), length-size), 0)
	moved := float64(to - o)
	switch {
	case size <= length || math.Abs(moved) < 0.01:
		return o, d
	case math.Abs(d-moved) < 0.01:
		return to, 0
	}
	return to, d - moved
}

// placeRect places a picture of picW×picH pixels, z.scale times as large as
// fits box, at z.origin in room, the part of box that shows it: kept over room
// where it is larger and centered where it is not.
func placeRect(box, room core.Size, picW, picH int, z zoomed) core.Bounds {
	fit := fitRect(box, picW, picH)
	if fit.Size.Width <= 0 {
		return fit
	}
	k := core.Points(max(z.scale, 1))
	w, h := fit.Size.Width*k, fit.Size.Height*k
	place := func(o, size, length core.Points) core.Points {
		if size <= length {
			return (length - size) / 2
		}
		return min(max(o, length-size), 0)
	}
	return core.Bounds{
		Origin: core.Point{X: place(z.origin.X, w, room.Width), Y: place(z.origin.Y, h, room.Height)},
		Size:   core.Size{Width: w, Height: h},
	}
}

// pinchZoom is the zoom a pinch of scale makes from start, keeping the
// picture's point under from under to, up to most. A view that shrank may
// start past it, and then goes no further.
func pinchZoom(start zoomed, scale, most float64, from, to core.Point) zoomed {
	z := min(max(start.scale*scale, 1), max(most, start.scale))
	k := core.Points(z / start.scale)
	return zoomed{scale: z, box: start.box, origin: core.Point{
		X: to.X - (from.X-start.origin.X)*k,
		Y: to.Y - (from.Y-start.origin.Y)*k,
	}}
}

// padPoint is where p is in the view, for a picture placed at pic.
func padPoint(pic core.Bounds, picW, picH int, p padPointer) core.Point {
	return core.Point{
		X: pic.Origin.X + core.Points(p.x/float64(picW))*pic.Size.Width,
		Y: pic.Origin.Y + core.Points(p.y/float64(picH))*pic.Size.Height,
	}
}

// keepInView is where a picture placed at pic goes so that at stays padMargin
// away from the edges of box.
func keepInView(box core.Size, pic core.Bounds, at core.Point) core.Point {
	shift := func(v, length core.Points) core.Points {
		m := length * padMargin
		return max(m-v, 0) - max(v-(length-m), 0)
	}
	return core.Point{X: pic.Origin.X + shift(at.X, box.Width), Y: pic.Origin.Y + shift(at.Y, box.Height)}
}

// atLeastHigh enlarges a cursor's bounds about its hot spot to height.
func atLeastHigh(b core.Bounds, c cursorSnapshot, height core.Points) core.Bounds {
	if b.Size.Height <= 0 || b.Size.Height >= height {
		return b
	}
	k := height / b.Size.Height
	hotX := b.Size.Width * core.Points(c.hotX) / core.Points(c.width)
	hotY := b.Size.Height * core.Points(c.hotY) / core.Points(c.height)
	b.Origin.X -= hotX * (k - 1)
	b.Origin.Y -= hotY * (k - 1)
	b.Size.Width *= k
	b.Size.Height = height
	return b
}

// mapPointer converts a point in the view into picture pixel coordinates
// [0, picW-1] × [0, picH-1] of the picture placed at pic, clamping points
// outside it to its edges.
func mapPointer(pos core.Point, pic core.Bounds, picW, picH int) (x, y int, ok bool) {
	if pic.Size.Width <= 0 || pic.Size.Height <= 0 {
		return 0, 0, false
	}
	nx := (float64(pos.X) - float64(pic.Origin.X)) / float64(pic.Size.Width)
	ny := (float64(pos.Y) - float64(pic.Origin.Y)) / float64(pic.Size.Height)
	px := int(math.Floor(nx * float64(picW)))
	py := int(math.Floor(ny * float64(picH)))
	px = max(0, min(px, picW-1))
	py = max(0, min(py, picH-1))
	return px, py, true
}

// cursorBounds places the remote cursor's image in view points over pic,
// aligning its hot spot with (c.x, c.y) in picture pixels.
func cursorBounds(pic core.Bounds, picW, picH int, c cursorSnapshot) core.Bounds {
	if picW <= 0 || picH <= 0 || c.width <= 0 || c.height <= 0 {
		return core.Bounds{}
	}
	sx := float64(pic.Size.Width) / float64(picW)
	sy := float64(pic.Size.Height) / float64(picH)
	return core.Bounds{
		Origin: core.Point{
			X: pic.Origin.X + core.Points(float64(c.x-c.hotX)*sx),
			Y: pic.Origin.Y + core.Points(float64(c.y-c.hotY)*sy),
		},
		Size: core.Size{
			Width:  core.Points(float64(c.width) * sx),
			Height: core.Points(float64(c.height) * sy),
		},
	}
}

// cursorBoundsAt places the remote cursor's image in view points over pic,
// aligning its hot spot with the local pointer position pos clamped to pic.
func cursorBoundsAt(pic core.Bounds, picW, picH int, c cursorSnapshot, pos core.Point) core.Bounds {
	if picW <= 0 || picH <= 0 || c.width <= 0 || c.height <= 0 || pic.Size.Width <= 0 || pic.Size.Height <= 0 {
		return core.Bounds{}
	}
	sx := float64(pic.Size.Width) / float64(picW)
	sy := float64(pic.Size.Height) / float64(picH)
	x := min(max(pos.X, pic.Origin.X), pic.Origin.X+pic.Size.Width)
	y := min(max(pos.Y, pic.Origin.Y), pic.Origin.Y+pic.Size.Height)
	return core.Bounds{
		Origin: core.Point{
			X: x - core.Points(float64(c.hotX)*sx),
			Y: y - core.Points(float64(c.hotY)*sy),
		},
		Size: core.Size{
			Width:  core.Points(float64(c.width) * sx),
			Height: core.Points(float64(c.height) * sy),
		},
	}
}

func mouseButton(b core.MouseButton) Buttons {
	switch b {
	case core.MouseButtonLeft:
		return ButtonLeft
	case core.MouseButtonRight:
		return ButtonRight
	case core.MouseButtonMiddle:
		return ButtonMiddle
	case core.MouseButtonBack:
		return ButtonBack
	case core.MouseButtonForward:
		return ButtonForward
	default:
		return 0
	}
}

// wheelDelta converts NSGo's WheelEvent.Delta (+right, +down in points) to
// the protocol's 120ths of a notch (+right, +up).
func wheelDelta(delta core.Point) (dx, dy int) {
	dx = int(math.Round(float64(delta.X) * 120.0 / wheelNotchPoints))
	dy = int(math.Round(-float64(delta.Y) * 120.0 / wheelNotchPoints))
	return dx, dy
}

func isDesktopOS(os core.OS) bool {
	return os == core.OSMacOS || os == core.OSWindows || os == core.OSLinux
}

// filterDesktopTouches removes the mouse-synthesized finger (ID 0) that
// NSGo's desktop backends report alongside real touchscreen fingers (ID >= 1),
// returning false when no real touch changed in e.
func filterDesktopTouches(e core.TouchEvent) (core.TouchEvent, bool) {
	hasMouse := false
	for _, t := range e.Touches {
		if t.ID == 0 {
			hasMouse = true
			break
		}
	}
	if !hasMouse {
		return e, len(e.Touches) > 0
	}
	kept := make([]core.Touch, 0, len(e.Touches)-1)
	anyChanged := false
	for _, t := range e.Touches {
		if t.ID == 0 {
			continue
		}
		if t.Changed {
			anyChanged = true
		}
		kept = append(kept, t)
	}
	if len(kept) == 0 || !anyChanged {
		return core.TouchEvent{}, false
	}
	e.Touches = kept
	return e, true
}
