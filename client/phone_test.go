package client

import (
	"math"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// frames lets app draw for d.
func frames(app *nsgotest.App, d time.Duration) {
	for ; d > 0; d -= 16 * time.Millisecond {
		app.Advance(16 * time.Millisecond)
	}
}

func about(a, b core.Points) bool { return math.Abs(float64(a-b)) <= 1 }

// phoneSize asks for a desktop of 1.3 times the view's points at a scale of 2.
func phoneSize(view core.Size) DisplaySize {
	w, h := int(math.Round(float64(view.Width)*1.3))*2, int(math.Round(float64(view.Height)*1.3))*2
	return DisplaySize{Width: w, Height: h, Scale: 2}
}

// The size an app names goes in the hello, and again at once as it changes; one
// that names none leaves the size to PictureScale.
func TestViewDisplaySize(t *testing.T) {
	var larger *core.Signal[float64]
	var ratio float64
	app, _, views, _ := startPhone(t, func(cx *core.Scope, v *SessionView) {
		ratio = max(float64(cx.Env().PixelRatio()), 1)
		larger = core.NewSignal(cx, 1.5)
		v.DisplaySize = func(view core.Size) DisplaySize {
			k := larger.Get()
			return DisplaySize{Width: int(float64(view.Width) * k * 2), Height: int(float64(view.Height) * k * 2), Scale: 2}
		}
	})
	app.Post(func() { larger.Set(2) })
	app.Settle()
	app.WaitUntil(sessionWait, func() bool { return len(views()) == 2 })
	app.Post(func() { larger.Set(0) })
	app.Settle()
	app.WaitUntil(sessionWait, func() bool { return len(views()) == 3 })
	box := app.Find("id:session").Frame.Size
	want := []wire.View{
		{Width: uint32(box.Width * 3), Height: uint32(box.Height * 3), Scale: 2},
		{Width: uint32(box.Width * 4), Height: uint32(box.Height * 4), Scale: 2},
		{Width: uint32(float64(box.Width) * ratio), Height: uint32(float64(box.Height) * ratio), Scale: float32(ratio)},
	}
	for i, v := range views() {
		if v != want[i] {
			t.Errorf("the server heard %v, want %v", views(), want)
			break
		}
	}
}

// What the app reads to name a size may change without another size, as with
// how its touches act: the picture then stays where the user zoomed it to.
func TestViewKeepsZoomAtSameSize(t *testing.T) {
	var trackpad *core.Signal[bool]
	var scale *core.Signal[float64]
	app, _, views, _ := startPhone(t, func(cx *core.Scope, v *SessionView) {
		trackpad, scale = core.NewSignal(cx, false), core.NewSignal(cx, 1.0)
		v.Trackpad = trackpad.Get
		v.OneFingerScrolls = func() bool { return !trackpad.Get() }
		v.DisplaySize = func(view core.Size) DisplaySize {
			trackpad.Get()
			d := phoneSize(view)
			d.Width = int(float64(d.Width) * scale.Get())
			return d
		}
	})
	fitted := pictureFrame(app)
	pinch(app)
	frames(app, time.Second)
	zoomed := pictureFrame(app)
	if zoomed.Size.Width <= fitted.Size.Width {
		t.Fatalf("a pinch zoomed %v to %v", fitted, zoomed)
	}
	for _, on := range []bool{true, false} {
		app.Post(func() { trackpad.Set(on) })
		app.Settle()
		frames(app, time.Second)
		if got := pictureFrame(app); got != zoomed {
			t.Errorf("trackpad %v: the picture went from %v to %v", on, zoomed, got)
		}
	}
	if n := len(views()); n != 1 {
		t.Errorf("the server heard %v", views())
	}
	// Another size has another picture, shown as it opens.
	app.Post(func() { scale.Set(1.5) })
	app.Settle()
	frames(app, time.Second)
	if got := pictureFrame(app); got == zoomed || len(views()) != 2 {
		t.Errorf("at another size the picture stays at %v; the server heard %v", got, views())
	}
}

// The server's display follows the view and gets its own mode back, as the app
// switches, in one session.
func TestViewDisplayFollows(t *testing.T) {
	var follows *core.Signal[bool]
	app, session, views, _ := startPhone(t, func(cx *core.Scope, v *SessionView) {
		follows = core.NewSignal(cx, false)
		v.DisplayFollows = follows.Get
		v.DisplaySize = phoneSize
	})
	first := session()
	turn := func(on bool, want ...wire.View) {
		t.Helper()
		app.Post(func() { follows.Set(on) })
		app.Settle()
		app.WaitUntil(sessionWait, func() bool { return len(views()) >= len(want) })
		time.Sleep(20 * time.Millisecond)
		got := views()
		if len(got) != len(want) {
			t.Fatalf("the server heard %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("the server heard %v, want %v", got, want)
			}
		}
	}
	// What the app names, whatever the device's own pixels.
	zero, tall := wire.View{}, wire.View{Width: 1014, Height: 2194, Scale: 2}
	turn(false, zero)
	turn(true, zero, tall) // without waiting for the size to settle
	pinch(app)
	turn(false, zero, tall, zero)
	if got, want := pictureFrame(app).Size.Width, core.Points(390); !about(got, want) {
		t.Errorf("the display's own mode shows %v wide, want it as it opens", got)
	}
	// Kept, it hears of no turn, and following again gets the size of now.
	app.Resize(844, 390)
	app.Advance(2 * resizeSettleDelay)
	turn(false, zero, tall, zero)
	wide := wire.View{Width: 2194, Height: 1014, Scale: 2}
	turn(true, zero, tall, zero, wide)
	if session() != first {
		t.Error("the session was started again")
	}
}

// What covers the view's bottom moves the picture and nothing else: the
// place last tapped comes in sight above it, and goes back after.
func TestViewCovered(t *testing.T) {
	const keyboard = 336
	for name, c := range map[string]struct{ follows, fill bool }{
		"kept":            {false, true},
		"followed":        {true, true},
		"kept and fitted": {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			var covered *core.Signal[core.Points]
			app, _, views, _ := startPhone(t, func(cx *core.Scope, v *SessionView) {
				covered = core.NewSignal(cx, core.Points(0))
				v.Covered = covered.Get
				v.OneFingerScrolls = func() bool { return true }
				v.Fill = func() bool { return c.fill }
				v.DisplayFollows = func() bool { return c.follows }
			})
			cover := func(points core.Points) {
				app.Post(func() { covered.Set(points) })
				frames(app, time.Second)
			}
			open := pictureFrame(app)
			if c.fill && !about(open.Size.Height, 844) || !c.fill && !about(open.Size.Width, 390) {
				t.Fatalf("the picture opens at %v", open)
			}

			app.Touch("id:session", core.Point{X: 200, Y: 440}).Lift()
			if c.fill {
				// Low in the view, where the keyboard comes.
				app.Advance(time.Second)
				app.Touch("id:session", core.Point{X: 200, Y: 760}).Lift()
			}
			cover(keyboard)
			got := pictureFrame(app)
			if got.Size != open.Size || got.Origin.X != open.Origin.X {
				t.Errorf("covered, the picture is at %v, want the size and side of %v", got, open)
			}
			room := core.Points(844 - keyboard)
			if tapped := 760 + got.Origin.Y - open.Origin.Y; c.fill && !about(tapped, room-tapMargin) {
				t.Errorf("the place tapped is at %v, want it at %v", tapped, room-tapMargin)
			}
			if !c.fill && !about(got.Origin.Y+got.Size.Height/2, room/2) {
				t.Errorf("the whole picture is at %v, want it in the middle of what is left", got)
			}

			// A bar over the keyboard makes it cover more.
			cover(keyboard + 52)
			if y := pictureFrame(app).Origin.Y; c.fill && !about(y, got.Origin.Y-52) {
				t.Errorf("under a bar the picture is at %v, want %v", y, got.Origin.Y-52)
			}
			// Turned with the keyboard up, the size is the whole view's.
			before := len(views())
			app.Resize(844, 390)
			app.Advance(2 * resizeSettleDelay)
			if c.follows {
				app.WaitUntil(sessionWait, func() bool { return len(views()) == 2 })
			}
			app.Resize(390, 844)
			app.Advance(2 * resizeSettleDelay)
			cover(0)
			if got := pictureFrame(app); got != open {
				t.Errorf("uncovered, the picture is at %v, want %v", got, open)
			}
			if !c.follows {
				if got := views(); len(got) != 1 {
					t.Errorf("the server heard %v", got)
				}
				return
			}
			if before != 1 {
				t.Errorf("the server heard %v as the keyboard came", views()[:before])
			}
			app.WaitUntil(sessionWait, func() bool { return len(views()) == 3 })
			want := []wire.View{{Width: 390, Height: 844, Scale: 1}, {Width: 844, Height: 390, Scale: 1}, {Width: 390, Height: 844, Scale: 1}}
			for i, v := range views() {
				if v != want[i] {
					t.Errorf("the server heard %v, want %v", views(), want)
				}
			}
		})
	}
}

// The picture is seen to move as the keyboard does, not at once, and what the
// user moves meanwhile stays moved.
func TestViewCoveredMoves(t *testing.T) {
	var covered *core.Signal[core.Points]
	app, _, _, _ := startPhone(t, func(cx *core.Scope, v *SessionView) {
		covered = core.NewSignal(cx, core.Points(0))
		v.KeepDisplay, v.Covered = true, covered.Get
		v.OneFingerScrolls = func() bool { return true }
		v.Fill = func() bool { return true }
	})
	app.Touch("id:session", core.Point{X: 200, Y: 760}).Lift()
	app.Post(func() { covered.Set(336) })
	app.Settle()
	var at []core.Points
	for range 30 {
		at = append(at, pictureFrame(app).Origin.Y)
		app.Advance(16 * time.Millisecond)
	}
	end := at[len(at)-1]
	if at[0] < -1 || at[4] >= at[0] || at[4] <= end || at[8] >= at[4] {
		t.Errorf("the picture went by %v, want it to go smoothly", at)
	}

	f := app.Touch("id:session", core.Point{X: 200, Y: 100})
	f.Move(core.Point{X: 100, Y: 100})
	app.Advance(time.Second)
	f.Lift()
	moved := pictureFrame(app)
	app.Post(func() { covered.Set(0) })
	frames(app, time.Second)
	if got := pictureFrame(app); !about(got.Origin.X, moved.Origin.X) || !about(got.Origin.Y, 0) {
		t.Errorf("uncovered, the picture is at %v, want it at the side %v it was moved to", got, moved)
	}
}

// Filled, a monitor's picture on a phone held upright scrolls up and down and
// moves to the sides; pinched in, it shows whole. One of about the view's
// shape opens fitted.
func TestViewFill(t *testing.T) {
	app, _, _, input := startPhone(t, func(_ *core.Scope, v *SessionView) {
		v.KeepDisplay = true
		v.OneFingerScrolls = func() bool { return true }
		v.Fill = func() bool { return true }
	})
	open := pictureFrame(app)
	if !about(open.Size.Height, 844) || !about(open.Origin.X, (390-open.Size.Width)/2) {
		t.Fatalf("the picture opens at %v, want its middle as high as the view", open)
	}
	f := app.Touch("id:session", core.Point{X: 200, Y: 400})
	f.Move(core.Point{X: 200, Y: 300})
	app.Advance(time.Second)
	f.Lift()
	expectPointer(t, input, 1280+int32(5*2560/float64(open.Size.Width)), 682, 0)
	expectWheel(t, input, 0, -240)
	f = app.Touch("id:session", core.Point{X: 200, Y: 400})
	f.Move(core.Point{X: 100, Y: 400})
	app.Advance(time.Second)
	f.Lift()
	expectNoInput(t, input, 50*time.Millisecond)
	if got := pictureFrame(app); !about(got.Origin.X, open.Origin.X-100) {
		t.Errorf("a finger moved the picture to %v, want it 100 to the left of %v", got, open)
	}

	app.Resize(844, 390)
	app.Resize(390, 844)
	a, b := app.Touch("id:session", core.Point{X: 20, Y: 420}), app.Touch("id:session", core.Point{X: 370, Y: 420})
	a.Move(core.Point{X: 190, Y: 420})
	b.Move(core.Point{X: 200, Y: 420})
	b.Lift()
	a.Lift()
	if got := pictureFrame(app); !about(got.Size.Width, 390) {
		t.Errorf("pinched in, the picture is at %v, want all of it", got)
	}

	for _, c := range []struct {
		box  core.Size
		want float64
	}{
		{core.Size{Width: 844, Height: 390}, 1},
		{core.Size{Width: 1920, Height: 1200}, 1},
		{core.Size{Width: 390, Height: 844}, 844 / (390 * 9.0 / 16)},
	} {
		if got := opened(c.box, 2560, 1440, true); math.Abs(got.scale-c.want) > 1e-3 {
			t.Errorf("in %v it opens at %v, want %v", c.box, got.scale, c.want)
		}
		if got := opened(c.box, 2560, 1440, false); got.scale != 1 {
			t.Errorf("in %v it opens at %v unasked", c.box, got.scale)
		}
	}
}

// A view turned into a trackpad has the pointer in sight, goes on from where a
// tap left it, and ends a gesture as it began.
func TestViewTrackpadSwitch(t *testing.T) {
	var pad *core.Signal[bool]
	app, _, _, input := startPhone(t, func(cx *core.Scope, v *SessionView) {
		pad = core.NewSignal(cx, false)
		v.KeepDisplay, v.Trackpad = true, pad.Get
		v.OneFingerScrolls = func() bool { return true }
		v.Fill = func() bool { return true }
	})
	turn := func(on bool) {
		app.Post(func() { pad.Set(on) })
		app.Settle()
	}
	// The view's middle lies between two rows, which platforms round apart.
	middle := func(b wire.Buttons) {
		t.Helper()
		p, ok := nextInput(t, input).(*wire.Pointer)
		if !ok || p.X != 1280 || p.Y != 719 && p.Y != 720 || p.Buttons != b {
			t.Fatalf("got %+v, want the middle with buttons %d", p, b)
		}
	}
	// The server's pointer is at 0, 0, left of what the view shows.
	turn(true)
	middle(0)
	turn(false)

	app.Touch("id:session", core.Point{X: 195, Y: 422}).Lift()
	for _, b := range []wire.Buttons{0, wire.ButtonLeft, 0} {
		middle(b)
	}
	turn(true)
	expectNoInput(t, input, 50*time.Millisecond)
	app.Touch("id:session", core.Point{X: 20, Y: 20}).Lift()
	middle(wire.ButtonLeft)
	middle(0)

	// A drag begun with the pointer lets go of the button there.
	f := app.Touch("id:session", core.Point{X: 20, Y: 20})
	app.Advance(holdTime)
	middle(wire.ButtonLeft)
	turn(false)
	f.Lift()
	middle(0)
	expectNoInput(t, input, 50*time.Millisecond)
}

// A server from before a zero view gave the mode back is asked for it.
func TestSetKeepDisplayOldServer(t *testing.T) {
	old := giveBackWait
	giveBackWait = 100 * time.Millisecond
	t.Cleanup(func() { giveBackWait = old })
	s, peer := connectPipeCaps(t, &fakeDecoders{codecs: []string{"h264"}}, Config{Width: 1170, Height: 2532, Scale: 3}, wire.CapDisplays)
	list := func(width, height uint32) {
		peer.conn.Send(&wire.DisplayList{Shown: "a", Displays: []wire.DisplayInfo{{ID: "a", Width: width, Height: height, Scale: 1}}})
		deadline := time.Now().Add(5 * time.Second)
		for l := s.Displays(); len(l.Displays) == 0 || l.Displays[0].Width != int(width); l = s.Displays() {
			if time.Now().After(deadline) {
				t.Fatal("no display list")
			}
			time.Sleep(time.Millisecond)
		}
	}
	list(2048, 1152)
	list(1280, 1024)
	if err := s.SetKeepDisplay(true); err != nil {
		t.Fatal(err)
	}
	if v := nextMsg[*wire.View](t, peer.received); *v != (wire.View{}) {
		t.Errorf("keeping the display sent %v", v)
	}
	if v := nextMsg[*wire.View](t, peer.received); *v != (wire.View{Width: 2048, Height: 1152, Scale: 1}) {
		t.Errorf("a server that did nothing was asked for %v", v)
	}

	// One that gave it back is not, nor one that follows again by then.
	if err := s.SetKeepDisplay(false); err != nil {
		t.Fatal(err)
	}
	s.Resize(1000, 2000, 3)
	nextMsg[*wire.View](t, peer.received)
	s.SetKeepDisplay(true)
	nextMsg[*wire.View](t, peer.received)
	list(2048, 1152)
	expectNoInput(t, peer.received, 2*giveBackWait)
}
