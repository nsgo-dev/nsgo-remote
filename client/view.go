package client

import (
	"image"
	"math"
	"time"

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

// View draws a session's picture and cursor and sends input and settled
// view sizes back to the server. Children draw above the picture and cursor.
// Touches are the mouse: a tap clicks, a two-finger tap right-clicks, a
// drag holds the left button, two fingers scroll and a pinch zooms the
// picture, which a pinch back out and a new view size restore.
type View struct {
	Session  *Session
	Style    core.Style
	Class    string
	Children []core.Node
	TestID   string
}

type frameRef struct {
	img     *image.RGBA
	version uint64
}

// Render implements core.Node.
func (v View) Render(cx *core.Scope) core.Node {
	s := v.Session
	box := core.NewSignal(cx, core.Size{})
	frame := core.NewSignal(cx, frameRef{})
	cursor := core.NewSignal(cx, cursorSnapshot{})
	// zoom is how far a pinch zoomed the picture in, placed at origin.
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
	)

	var lastW, lastH int
	var lastScale float64
	if s != nil {
		lastW, lastH, lastScale = s.cfg.Width, s.cfg.Height, s.cfg.Scale
	}

	tick := func() {
		if s == nil {
			return
		}
		if img, changed := s.frames.present(); changed {
			ver := frame.GetUntracked().version + 1
			frame.Set(frameRef{img: img, version: ver})
		}
		if c := s.frames.cursor(); c.seq != lastCursorSq {
			lastCursorSq = c.seq
			cursor.Set(c)
		}
	}

	if s != nil {
		var loop func(time.Time)
		loop = func(time.Time) {
			if stopped {
				return
			}
			tick()
			stopFrame = cx.RequestAnimationFrame(loop)
		}
		stopFrame = cx.RequestAnimationFrame(loop)

		cx.Effect(func() {
			sz := box.Get()
			scale := float64(cx.Env().PixelRatio())
			if scale <= 0 {
				scale = 1
			}
			w := int(math.Round(float64(sz.Width) * scale))
			h := int(math.Round(float64(sz.Height) * scale))
			if w <= 0 || h <= 0 {
				return
			}
			zoom.Set(zoomed{scale: 1})
			if stopResize != nil {
				stopResize()
				stopResize = nil
			}
			if w == lastW && h == lastH && scale == lastScale {
				return
			}
			targetW, targetH, targetScale := w, h, scale
			stopResize = cx.AfterFunc(resizeSettleDelay, func() {
				stopResize = nil
				if stopped {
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

	picSize := func(tracked bool) (int, int) {
		var f frameRef
		if tracked {
			f = frame.Get()
		} else {
			f = frame.GetUntracked()
		}
		if f.img == nil {
			return 0, 0
		}
		b := f.img.Rect
		return b.Dx(), b.Dy()
	}

	// placed is where the picture is in the view.
	placed := func(tracked bool) core.Bounds {
		if tracked {
			pw, ph := picSize(true)
			return placeRect(box.Get(), pw, ph, zoom.Get())
		}
		pw, ph := picSize(false)
		return placeRect(box.GetUntracked(), pw, ph, zoom.GetUntracked())
	}

	sendPointer := func(pos core.Point) {
		if s == nil {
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

	releaseAll := func() {
		if s == nil {
			return
		}
		for u := range heldKeys {
			_ = s.Key(u, false)
			delete(heldKeys, u)
		}
		if buttons != 0 && hasLastPos {
			buttons = 0
			_ = s.Pointer(lastPX, lastPY, 0)
		} else {
			buttons = 0
		}
	}

	touches := newTouchGestures(touchActions{
		pointer: func(at core.Point, b Buttons) {
			buttons = b
			sendPointer(at)
		},
		wheel: func(dx, dy int) {
			if s != nil {
				_ = s.Wheel(dx, dy)
			}
		},
		zoom: func(scale float64, from, to core.Point) {
			if pinchFrom.scale == 0 {
				pinchFrom = zoomed{scale: zoom.GetUntracked().scale, origin: placed(false).Origin}
			}
			zoom.Set(pinchZoom(pinchFrom, scale, from, to))
		},
		zoomEnd: func() {
			pinchFrom = zoomed{}
			if z := zoom.GetUntracked(); z.scale > 1 {
				// Keep the picture where the view shows it.
				zoom.Set(zoomed{scale: z.scale, origin: placed(false).Origin})
			}
		},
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

	cursorImg := core.Image{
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
			if !c.visible || pw <= 0 || ph <= 0 {
				return core.Style{Position: core.Absolute, Width: core.Pt(0), Height: core.Pt(0)}
			}
			cb := cursorBounds(placed(true), pw, ph, c)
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
		Children: []core.Node{picture, cursorImg},
	}

	children := make([]core.Node, 0, 1+len(v.Children))
	children = append(children, surface)
	children = append(children, v.Children...)

	return core.View{
		Ref:   &ref,
		Class: v.Class,
		StyleFunc: func() core.Style {
			st := baseStyle
			if cursor.Get().hasImg {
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
			ref.Focus()
			buttons |= mouseButton(e.Button)
			sendPointer(e.Position)
		},
		OnMouseUp: func(e core.MouseButtonEvent) {
			buttons &^= mouseButton(e.Button)
			sendPointer(e.Position)
		},
		OnMouseMove: func(e core.MouseEvent) {
			sendPointer(e.Position)
		},
		OnWheel: func(e core.WheelEvent) {
			if s == nil {
				return
			}
			dx, dy := wheelDelta(e.Delta)
			if dx != 0 || dy != 0 {
				_ = s.Wheel(dx, dy)
			}
		},
		OnTouch: func(e core.TouchEvent) {
			if s == nil {
				return
			}
			// iPhones and iPads give views no keys, so a touch leaves the
			// focus, and the software keyboard, where they are.
			if e.Phase == core.TouchStart && cx.Env().OS() != core.OSIOS {
				ref.Focus()
			}
			touches.handle(e)
		},
		OnKeyDown: func(e core.KeyEvent) bool {
			if s == nil {
				return false
			}
			if usage := hidUsage(e); usage != 0 {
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
			if s == nil {
				return
			}
			if usage := hidUsage(e); usage != 0 {
				delete(heldKeys, usage)
				_ = s.Key(usage, false)
			}
		},
		OnBlur: releaseAll,
	}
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
// view, and where its top-left corner is in the view.
type zoomed struct {
	scale  float64
	origin core.Point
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
// picture's point under from under to.
func pinchZoom(start zoomed, scale float64, from, to core.Point) zoomed {
	z := min(max(start.scale*scale, 1), maxZoom)
	k := core.Points(z / start.scale)
	return zoomed{scale: z, origin: core.Point{
		X: to.X - (from.X-start.origin.X)*k,
		Y: to.Y - (from.Y-start.origin.Y)*k,
	}}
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
