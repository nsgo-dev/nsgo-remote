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

// maxZoom is how far a pinch zooms the picture in.
const maxZoom = 5.0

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
// server's display may follow it; in a session with Config.KeepDisplay or one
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
	// InvertScroll, when set and returning true, negates mouse wheel deltas
	// sent to the server.
	InvertScroll func() bool
	// OneFingerScrolls, when set and returning true, makes a one-finger drag
	// scroll, or move a zoomed picture, rather than hold the left button,
	// and a finger held still right-click.
	OneFingerScrolls func() bool
	// Trackpad, when set and returning true, makes the view a trackpad for
	// fingers, whatever OneFingerScrolls says: one moves the server's pointer
	// from where it is, a tap clicks there, one that first held still drags,
	// and two scroll or right-click there. A zoomed picture follows the
	// pointer.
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
	zoom := core.NewSignal(cx, zoomed{scale: 1})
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
	)

	var lastW, lastH int
	var lastScale float64
	if s != nil {
		lastW, lastH, lastScale = s.cfg.Width, s.cfg.Height, s.cfg.Scale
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

	zoomNow := func() zoomed {
		pw, ph := picSize(false)
		return zoom.GetUntracked().in(box.GetUntracked(), pw, ph)
	}

	// placed is where the picture is in the view.
	placed := func(tracked bool) core.Bounds {
		if tracked {
			pw, ph := picSize(true)
			return placeRect(box.Get(), pw, ph, zoom.Get().in(box.Get(), pw, ph))
		}
		pw, ph := picSize(false)
		return placeRect(box.GetUntracked(), pw, ph, zoomNow())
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
		_ = s.Pointer(lastPX, lastPY, buttons)
	}

	padSlide := func(dx, dy float64) {
		pw, ph := picSize(false)
		pic := placed(false)
		if s == nil || pw <= 0 || ph <= 0 || pic.Size.Width <= 0 || pic.Size.Height <= 0 {
			return
		}
		p := padAt()
		p.x = min(max(p.x+dx/float64(pic.Size.Width)*float64(pw), 0), float64(pw-1))
		p.y = min(max(p.y+dy/float64(pic.Size.Height)*float64(ph), 0), float64(ph-1))
		if z := zoomNow(); z.scale > 1 {
			z.origin = keepInView(z.box, pic, padPoint(pic, pw, ph, p))
			zoom.Set(z)
		}
		padSend(p)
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
			stopFrame = cx.RequestAnimationFrame(loop)
		}
		stopFrame = cx.RequestAnimationFrame(loop)

		var (
			lastBox      core.Size
			lastZoomBox  core.Size
			hasBox       bool
			hasZoomBox   bool
			lastPicScale float64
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
			// The display follows the view to another picture; otherwise the
			// picture stays, and zoomNow what was zoomed to.
			follows := s.sendsSize()
			if sz.Width > 0 && sz.Height > 0 && (!hasZoomBox || sz != lastZoomBox) {
				lastZoomBox, hasZoomBox = sz, true
				if follows {
					zoom.Set(zoomed{scale: 1})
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
			w, h, scale := requestedViewSize(sz, pixelRatio, picScale)
			if w <= 0 || h <= 0 {
				return
			}
			boxChanged := !hasBox || sz != lastBox
			picScaleChanged := hasBox && picScale != lastPicScale
			lastBox, hasBox, lastPicScale = sz, true, picScale

			zoom.Set(zoomed{scale: 1})
			if stopResize != nil {
				stopResize()
				stopResize = nil
			}
			if w == lastW && h == lastH && scale == lastScale {
				return
			}
			if picScaleChanged && !boxChanged {
				if stopped || isReadOnly(false) {
					return
				}
				lastW, lastH, lastScale = w, h, scale
				_ = s.Resize(w, h, scale)
				return
			}
			targetW, targetH, targetScale := w, h, scale
			stopResize = cx.AfterFunc(resizeSettleDelay, func() {
				stopResize = nil
				if stopped || isReadOnly(false) {
					return
				}
				if targetW == lastW && targetH == lastH && targetScale == lastScale {
					return
				}
				lastW, lastH, lastScale = targetW, targetH, targetScale
				_ = s.Resize(targetW, targetH, targetScale)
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

	touches := newTouchGestures(touchActions{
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
				pinchFrom.origin = placed(false).Origin
			}
			zoom.Set(pinchZoom(pinchFrom, scale, from, to))
		},
		zoomEnd: func() {
			pinchFrom = zoomed{}
			if z := zoomNow(); z.scale > 1 {
				// Keep the picture where the view shows it.
				z.origin = placed(false).Origin
				zoom.Set(z)
			}
		},
		oneScrolls: func() bool { return v.OneFingerScrolls != nil && core.Untracked(cx, v.OneFingerScrolls) },
		zoomedIn:   func() bool { return zoomNow().scale > 1 },
		onPad: func() bool {
			return v.Trackpad != nil && core.Untracked(cx, v.Trackpad) && !isReadOnly(false)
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
// Command where apple and Control elsewhere.
func isShortcut(e core.KeyEvent, shortcuts []string, apple bool) bool {
	if len(shortcuts) == 0 {
		return false
	}
	pressed := e.Shortcut()
	if pressed == "" {
		return false
	}
	for _, k := range shortcuts {
		if core.NormalizeShortcut(k, apple) == pressed {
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
// view, and where its top-left corner is in the view, whose size is box.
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
	was, fit := placeRect(z.box, picW, picH, z), fitRect(box, picW, picH)
	if was.Size.Width <= 0 || fit.Size.Width <= 0 || was.Size.Width <= fit.Size.Width {
		return zoomed{scale: 1, box: box}
	}
	return zoomed{scale: float64(was.Size.Width / fit.Size.Width), box: box, origin: core.Point{
		X: was.Origin.X + (box.Width-z.box.Width)/2,
		Y: was.Origin.Y + (box.Height-z.box.Height)/2,
	}}
}

// placeRect places a picture of picW×picH pixels in box: fitted, or z.scale
// times as large at z.origin, kept over the view where it is larger and
// centered where it is not.
func placeRect(box core.Size, picW, picH int, z zoomed) core.Bounds {
	fit := fitRect(box, picW, picH)
	if z.scale <= 1 || fit.Size.Width <= 0 {
		return fit
	}
	w, h := fit.Size.Width*core.Points(z.scale), fit.Size.Height*core.Points(z.scale)
	place := func(o, size, length core.Points) core.Points {
		if size <= length {
			return (length - size) / 2
		}
		return min(max(o, length-size), 0)
	}
	return core.Bounds{
		Origin: core.Point{X: place(z.origin.X, w, box.Width), Y: place(z.origin.Y, h, box.Height)},
		Size:   core.Size{Width: w, Height: h},
	}
}

// pinchZoom is the zoom a pinch of scale makes from start, keeping the
// picture's point under from under to. A view that shrank may start past
// maxZoom, which then goes no further.
func pinchZoom(start zoomed, scale float64, from, to core.Point) zoomed {
	z := min(max(start.scale*scale, 1), max(maxZoom, start.scale))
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
