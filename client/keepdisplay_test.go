package client

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// startTurning shows a SessionView set changes on a phone, with a picture of
// 2560×1440, and returns the views the server has heard, its hello's first.
func startTurning(t *testing.T, set func(*SessionView)) (app *nsgotest.App, session func() *Session, views func() []wire.View) {
	t.Helper()
	app, session, views, _ = startPhone(t, func(_ *core.Scope, v *SessionView) { set(v) })
	return app, session, views
}

// startPhone is startTurning with a scope for set's signals, and returns the
// input the server hears too.
func startPhone(t *testing.T, set func(*core.Scope, *SessionView)) (app *nsgotest.App, session func() *Session, views func() []wire.View, input chan wire.Message) {
	t.Helper()
	input = make(chan wire.Message, 4096)
	var mu sync.Mutex
	var got []wire.View
	add := func(v wire.View) {
		mu.Lock()
		got = append(got, v)
		mu.Unlock()
	}
	var s *Session
	v := SessionView{
		Decoders: &fakeDecoders{codecs: []string{"h264"}}, NoAudio: true, NoClipboard: true,
		OnState: func(_ SessionState, now *Session) { s = now },
		Dial: func(context.Context) (io.ReadWriteCloser, error) {
			cli, srv := net.Pipe()
			go func() {
				conn, hello, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
				if err != nil {
					return
				}
				add(hello.View)
				conn.SendPicture(&wire.AccessUnit{Width: 2560, Height: 1440, Key: true, Data: []byte{1}})
				for {
					m, err := conn.Receive()
					if err != nil {
						return
					}
					if v, ok := m.(*wire.View); ok {
						add(*v)
						continue
					}
					input <- m
				}
			}()
			return cli, nil
		},
	}
	app = nsgotest.Start(t, func(cx *core.Scope) core.Node {
		set(cx, &v)
		return v
	}, nsgotest.Size(390, 844),
		nsgotest.Environment(core.Environment{OS: core.OSIOS, Idiom: core.IdiomPhone}))
	app.WaitFor("id:session", sessionWait)
	app.WaitUntil(sessionWait, func() bool {
		app.Advance(16 * time.Millisecond)
		return pictureFrame(app).Size.Width > 0
	})
	return app, func() *Session { return s }, func() []wire.View {
		mu.Lock()
		defer mu.Unlock()
		return append([]wire.View(nil), got...)
	}, input
}

// pictureFrame is where the picture is, in whole points, in a session drawn as
// an image.
func pictureFrame(app *nsgotest.App) core.Bounds {
	for _, v := range app.Query("id:session >> role:image") {
		if v.Kind == nsgotest.KindImage && v.Image.Source.Version > 0 {
			return v.Frame
		}
	}
	return core.Bounds{}
}

func pinch(app *nsgotest.App) {
	a := app.Touch("id:session", core.Point{X: 180, Y: 420})
	b := app.Touch("id:session", core.Point{X: 220, Y: 420})
	a.Move(core.Point{X: 120, Y: 420})
	b.Move(core.Point{X: 280, Y: 420})
	b.Lift()
	a.Lift()
}

// turns are the sizes a phone's view has as its keyboard opens, it turns,
// passing through a sliver, and turns back.
var turns = []core.Size{{Width: 390, Height: 508}, {Width: 844, Height: 54}, {Width: 844, Height: 190}, {Width: 844, Height: 390}, {Width: 390, Height: 844}}

// A session that keeps the display never sends a size, as it connects or as
// the view changes, and keeps what was zoomed to; one the display may follow
// sends each size and fits the picture again.
func TestSessionViewKeepDisplay(t *testing.T) {
	yes := func() bool { return true }
	for name, c := range map[string]struct {
		set         func(*SessionView)
		sends, zoom bool
	}{
		"follow":        {func(*SessionView) {}, true, false},
		"keep":          {func(v *SessionView) { v.KeepDisplay = true }, false, true},
		"keep trackpad": {func(v *SessionView) { v.KeepDisplay, v.Trackpad = true, yes }, false, true},
		"read-only":     {func(v *SessionView) { v.ReadOnly = yes }, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			app, session, views := startTurning(t, c.set)
			fitted := pictureFrame(app)
			pinch(app)
			zoomed := pictureFrame(app)
			if zoomed.Size.Width < 2*fitted.Size.Width {
				t.Fatalf("a pinch took the picture from %v to %v", fitted, zoomed)
			}
			for i, size := range turns {
				app.Resize(size.Width, size.Height)
				app.Advance(2 * resizeSettleDelay)
				if c.sends {
					app.WaitUntil(sessionWait, func() bool { return len(views()) == i+2 })
				}
				got := pictureFrame(app)
				if want := fitRect(size, 2560, 1440).Size.Width; !c.zoom && math.Abs(float64(got.Size.Width-want)) >= 1 {
					t.Errorf("in %v the picture is %v, want it fitted", size, got)
				}
				if c.zoom && math.Abs(float64(got.Size.Width-zoomed.Size.Width)) >= 1 {
					t.Errorf("in %v the picture is %v, want it as wide as %v", size, got, zoomed)
				}
			}
			if got := pictureFrame(app); c.zoom && got != zoomed {
				t.Errorf("turned back, the picture is at %v, want %v", got, zoomed)
			}
			if !c.sends {
				if err := session().Resize(800, 600, 1); !errors.Is(err, errors.ErrUnsupported) {
					t.Errorf("Resize = %v, want ErrUnsupported", err)
				}
				time.Sleep(50 * time.Millisecond)
				if got := views(); len(got) != 1 || got[0] != (wire.View{}) {
					t.Errorf("the server heard the views %v, want a zero one alone", got)
				}
			} else if got := views()[0]; got != (wire.View{Width: 390, Height: 844, Scale: 1}) {
				t.Errorf("the hello's view is %v", got)
			}
		})
	}
}

// Fitted by the user, the picture stays fitted, also after having been zoomed.
func TestSessionViewKeepDisplayFitted(t *testing.T) {
	app, _, _ := startTurning(t, func(v *SessionView) { v.KeepDisplay = true })
	check := func() {
		t.Helper()
		for _, size := range turns {
			app.Resize(size.Width, size.Height)
			if got, want := pictureFrame(app), fitRect(size, 2560, 1440); math.Abs(float64(got.Size.Width-want.Size.Width)) >= 1 {
				t.Errorf("in %v the picture is %v, want %v", size, got, want)
			}
		}
	}
	check()
	pinch(app)
	a := app.Touch("id:session", core.Point{X: 20, Y: 420})
	b := app.Touch("id:session", core.Point{X: 370, Y: 420})
	a.Move(core.Point{X: 180, Y: 420})
	b.Move(core.Point{X: 200, Y: 420})
	b.Lift()
	a.Lift()
	check()
}
