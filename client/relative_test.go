package client

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/oneo-me/nsgo-remote/internal/wire"
)

func TestRelativePointerArming(t *testing.T) {
	t0 := time.Unix(100, 0)
	hidden := func(seq uint64) cursorSnapshot { return cursorSnapshot{hidden: true, seq: seq} }

	var r relativePointer
	if r.shouldLock(t0, hidden(5), true, true) {
		t.Error("locked without a press")
	}

	// A game hides the cursor while the button is held.
	r.press(5)
	if r.shouldLock(t0, hidden(5), true, true) {
		t.Error("locked on a report from before the press")
	}
	if r.shouldLock(t0, cursorSnapshot{seq: 6}, true, true) {
		t.Error("locked on a visible cursor")
	}
	if r.shouldLock(t0, hidden(7), true, false) {
		t.Error("locked where deltas, the lock or the focus are unavailable")
	}
	if !r.shouldLock(t0, hidden(7), true, true) {
		t.Fatal("did not lock on the cursor hidden after a press")
	}
	r.lock()
	if r.shouldLock(t0, hidden(8), true, true) {
		t.Error("locked twice")
	}
	r.unlock()
	if r.shouldLock(t0, hidden(9), true, true) {
		t.Error("relocked without a new press after an unlock")
	}

	// A click shorter than the report's way back still starts it, but a
	// report long after the release does not.
	r.press(9)
	if r.shouldLock(t0, hidden(9), false, true) {
		t.Error("locked before the report")
	}
	if !r.shouldLock(t0.Add(relativeGrace), hidden(10), false, true) {
		t.Error("did not lock on a report just after a click")
	}
	r.lock()
	r.unlock()
	r.press(10)
	r.shouldLock(t0, hidden(10), false, true)
	if r.shouldLock(t0.Add(relativeGrace+time.Millisecond), hidden(11), false, true) {
		t.Error("locked on a report long after the click, as for a cursor hidden for typing")
	}
}

func TestRelativePointerDelta(t *testing.T) {
	var r relativePointer
	// 160 pixels shown 320 points wide: a point is half a pixel.
	pic := core.Bounds{Size: core.Size{Width: 320, Height: 200}}
	steps := []struct {
		dx, dy float64
		x, y   int
	}{
		{1, 1, 0, 0},
		{1, 1, 1, 1},
		{-3, 5, -1, 2},
		{-1, 0, -1, 0},
	}
	for _, s := range steps {
		if x, y := r.delta(s.dx, s.dy, pic, 160, 100, 1); x != s.x || y != s.y {
			t.Errorf("delta(%g, %g) = %d, %d; want %d, %d", s.dx, s.dy, x, y, s.x, s.y)
		}
	}
	// Windows' raw counts at a pixel ratio of 2 are half a point each.
	r = relativePointer{}
	unit := motionUnitsPerPoint(core.OSWindows, 2)
	if x, y := r.delta(8, -4, pic, 160, 100, unit); x != 2 || y != -1 {
		t.Errorf("Windows delta = %d, %d; want 2, -1", x, y)
	}
	if motionUnitsPerPoint(core.OSMacOS, 2) != 1 {
		t.Error("macOS deltas are points")
	}
	// A zoomed picture moves less per point.
	r = relativePointer{}
	if x, _ := r.delta(8, 0, core.Bounds{Size: core.Size{Width: 640, Height: 400}}, 160, 100, 1); x != 2 {
		t.Errorf("zoomed delta = %d, want 2", x)
	}
}

func expectDelta(t *testing.T, ch <-chan wire.Message, dx, dy int32, buttons wire.Buttons) {
	t.Helper()
	m := nextInput(t, ch)
	d, ok := m.(*wire.PointerDelta)
	if !ok {
		t.Fatalf("got %T %+v, want *wire.PointerDelta{DX:%d DY:%d Buttons:%d}", m, m, dx, dy, buttons)
	}
	if d.DX != dx || d.DY != dy || d.Buttons != buttons {
		t.Fatalf("got PointerDelta{DX:%d DY:%d Buttons:%d}, want {DX:%d DY:%d Buttons:%d}", d.DX, d.DY, d.Buttons, dx, dy, buttons)
	}
}

// startRelativeView shows a 160×100 picture fitted at x 40–360 of a
// 400×200 view, half a pixel a point, with the server's cursor visible,
// and a view to take the focus below it.
func startRelativeView(t *testing.T, caps wire.Capabilities, canLock bool) (*nsgotest.App, *Session, *wirePeer) {
	t.Helper()
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipeCaps(t, dec, Config{Width: 400, Height: 200, Scale: 1}, caps)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return core.View{Children: []core.Node{
			View{Session: s, TestID: "remote", Style: core.Style{Width: core.Pt(400), Height: core.Pt(200)}},
			core.View{TestID: "other", Focusable: func() bool { return true }, Style: core.Style{Height: core.Pt(10)}},
		}}
	}, nsgotest.Size(400, 210), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop, CanLockPointer: canLock}))
	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	peer.conn.Send(&wire.CursorShape{Width: 1, Height: 1, Pixels: []byte{0, 0, 0, 255}})
	setRemoteCursor(t, app, s, peer, 80, 50, true)
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		s.frames.mu.Lock()
		defer s.frames.mu.Unlock()
		return s.frames.shown != nil
	})
	return app, s, peer
}

// setRemoteCursor reports the server's cursor and lets the view see it.
func setRemoteCursor(t *testing.T, app *nsgotest.App, s *Session, peer *wirePeer, x, y int32, visible bool) {
	t.Helper()
	seq := s.frames.cursor().seq
	peer.conn.Send(&wire.CursorPosition{X: x, Y: y, Visible: visible})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		return s.frames.cursor().seq > seq
	})
	app.Advance(16 * time.Millisecond)
}

func TestViewRelativePointer(t *testing.T) {
	app, s, peer := startRelativeView(t, wire.CapPointerDelta, true)

	// The right button goes down on a visible cursor: an absolute press.
	app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonRight)
	expectPointer(t, peer.received, 80, 50, wire.ButtonRight)

	// The game hides the cursor: motion goes as deltas in picture pixels,
	// fractions kept, and moves of the locked pointer go nowhere.
	setRemoteCursor(t, app, s, peer, 80, 50, false)
	app.PointerDelta(10, -4)
	expectDelta(t, peer.received, 5, -2, wire.ButtonRight)
	app.PointerDelta(1, 1)
	app.PointerDelta(1, 1)
	expectDelta(t, peer.received, 1, 1, wire.ButtonRight)
	app.HoverAt("id:remote", core.Point{X: 300, Y: 20})
	expectNoInput(t, peer.received, 30*time.Millisecond)

	// Buttons change in place, in order with the motion.
	app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
	expectDelta(t, peer.received, 0, 0, wire.ButtonRight|wire.ButtonLeft)
	app.PointerDelta(-2, 0)
	expectDelta(t, peer.received, -1, 0, wire.ButtonRight|wire.ButtonLeft)
	app.MouseUpAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
	expectDelta(t, peer.received, 0, 0, wire.ButtonRight)
	app.MouseUpAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonRight)
	expectDelta(t, peer.received, 0, 0, 0)

	// The cursor stays hidden without a button, as a first-person game's
	// does, so motion still goes as deltas.
	app.Advance(time.Second)
	app.PointerDelta(4, 0)
	expectDelta(t, peer.received, 2, 0, 0)

	// The cursor shows again: the lock ends and the pointer is placed.
	setRemoteCursor(t, app, s, peer, 90, 40, true)
	app.PointerDelta(4, 0)
	app.HoverAt("id:remote", core.Point{X: 240, Y: 100})
	expectPointer(t, peer.received, 100, 50, 0)

	// Escape ends it too, and only a new press starts it again.
	app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonRight)
	expectPointer(t, peer.received, 80, 50, wire.ButtonRight)
	setRemoteCursor(t, app, s, peer, 80, 50, false)
	app.PointerDelta(2, 2)
	expectDelta(t, peer.received, 1, 1, wire.ButtonRight)
	app.Key("Escape")
	app.Advance(16 * time.Millisecond)
	app.PointerDelta(2, 2)
	app.HoverAt("id:remote", core.Point{X: 240, Y: 100})
	expectPointer(t, peer.received, 100, 50, wire.ButtonRight)
	setRemoteCursor(t, app, s, peer, 81, 50, false)
	app.PointerDelta(2, 2)
	app.HoverAt("id:remote", core.Point{X: 200, Y: 100})
	expectPointer(t, peer.received, 80, 50, wire.ButtonRight)
	app.MouseUpAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonRight)
	expectPointer(t, peer.received, 80, 50, 0)

	// Losing the focus releases the buttons in place and the lock.
	setRemoteCursor(t, app, s, peer, 80, 50, true)
	app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonRight)
	expectPointer(t, peer.received, 80, 50, wire.ButtonRight)
	setRemoteCursor(t, app, s, peer, 80, 50, false)
	app.PointerDelta(2, 0)
	expectDelta(t, peer.received, 1, 0, wire.ButtonRight)
	app.Focus("id:other")
	expectDelta(t, peer.received, 0, 0, 0)
	app.PointerDelta(2, 0)
	expectNoInput(t, peer.received, 30*time.Millisecond)
}

func TestViewRelativePointerNeedsServerAndLock(t *testing.T) {
	for _, c := range []struct {
		name    string
		caps    wire.Capabilities
		canLock bool
	}{
		{"older_server", 0, true},
		{"no_pointer_lock", wire.CapPointerDelta, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			app, s, peer := startRelativeView(t, c.caps, c.canLock)
			app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonRight)
			expectPointer(t, peer.received, 80, 50, wire.ButtonRight)
			setRemoteCursor(t, app, s, peer, 80, 50, false)
			app.PointerDelta(10, 0)
			app.HoverAt("id:remote", core.Point{X: 240, Y: 100})
			expectPointer(t, peer.received, 100, 50, wire.ButtonRight)
		})
	}
}

func TestViewRelativePointerIgnoresCursorHiddenBeforeClick(t *testing.T) {
	app, s, peer := startRelativeView(t, wire.CapPointerDelta, true)
	// An app hid the cursor for typing; a click shows it again.
	setRemoteCursor(t, app, s, peer, 80, 50, false)
	app.MouseDownAt("id:remote", core.Point{X: 240, Y: 100}, core.MouseButtonLeft)
	expectPointer(t, peer.received, 100, 50, wire.ButtonLeft)
	app.MouseUpAt("id:remote", core.Point{X: 240, Y: 100}, core.MouseButtonLeft)
	expectPointer(t, peer.received, 100, 50, 0)
	app.Advance(time.Second)
	// It hides again long after the click: still no lock.
	setRemoteCursor(t, app, s, peer, 100, 50, false)
	app.PointerDelta(10, 0)
	app.HoverAt("id:remote", core.Point{X: 200, Y: 100})
	expectPointer(t, peer.received, 80, 50, 0)
}
