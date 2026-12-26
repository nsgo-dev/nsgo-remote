package client

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

func TestMain(m *testing.M) { nsgotest.Main(m) }

// fakeDecoders is a headless decoder factory for unit tests.
type fakeDecoders struct {
	codecs   []string
	failNext atomic.Bool
	flushes  atomic.Int64
	mu       sync.Mutex
	color    color.RGBA
}

func (d *fakeDecoders) Codecs() []string { return d.codecs }

func (d *fakeDecoders) New(_ string, w, h int) (Decoder, error) {
	return &fakeDecoder{d: d, w: w, h: h}, nil
}

type fakeDecoder struct {
	d    *fakeDecoders
	w, h int
}

func (f *fakeDecoder) Decode(unit []byte) (image.Image, error) {
	if f.d.failNext.Swap(false) {
		return nil, errors.New("corrupt unit")
	}
	f.d.mu.Lock()
	c := f.d.color
	f.d.mu.Unlock()
	if c.A == 0 {
		c = color.RGBA{R: 0x20, G: 0x80, B: 0xe0, A: 0xff}
	}
	img := image.NewRGBA(image.Rect(0, 0, f.w, f.h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img, nil
}

func (f *fakeDecoder) Flush()       { f.d.flushes.Add(1) }
func (f *fakeDecoder) Close() error { return nil }

// wirePeer is the server side of an in-memory pipe for testing Session and View.
type wirePeer struct {
	conn     *wire.Conn
	received chan wire.Message
}

func connectPipe(t *testing.T, dec Decoders, cfg Config) (*Session, *wirePeer) {
	t.Helper()
	return connectPipeCaps(t, dec, cfg, 0)
}

// connectPipeCaps connects to a server announcing caps.
func connectPipeCaps(t *testing.T, dec Decoders, cfg Config, caps wire.Capabilities) (*Session, *wirePeer) {
	t.Helper()
	a, b := net.Pipe()
	peerCh := make(chan *wire.Conn, 1)
	errCh := make(chan error, 1)
	go func() {
		conn, _, err := wire.Open(b, wire.Hello{Codecs: []string{"h264"}, Capabilities: caps}, wire.DefaultHeartbeats)
		if err != nil {
			errCh <- err
			return
		}
		peerCh <- conn
	}()
	cfg.Decoders = dec
	s, err := Connect(a, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var pconn *wire.Conn
	select {
	case pconn = <-peerCh:
	case err := <-errCh:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("handshake timed out")
	}
	peer := &wirePeer{conn: pconn, received: make(chan wire.Message, 64)}
	go func() {
		for {
			m, err := pconn.Receive()
			if err != nil {
				return
			}
			peer.received <- m
		}
	}()
	t.Cleanup(func() {
		s.Close()
		pconn.Close("test done")
	})
	return s, peer
}

func nextMsg[T wire.Message](t *testing.T, ch <-chan wire.Message) T {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-ch:
			if v, ok := m.(T); ok {
				return v
			}
		case <-deadline:
			var zero T
			t.Fatalf("timed out waiting for %T", zero)
			return zero
		}
	}
}

func TestFitRect(t *testing.T) {
	// Pillarboxed: 160x100 in 400x200 -> 320x200 at (40, 0).
	b := fitRect(core.Size{Width: 400, Height: 200}, 160, 100)
	if b.Origin.X != 40 || b.Origin.Y != 0 || b.Size.Width != 320 || b.Size.Height != 200 {
		t.Errorf("pillarbox: got %+v, want (40,0) 320x200", b)
	}
	// Letterboxed: 200x100 in 200x200 -> 200x100 at (0, 50).
	b = fitRect(core.Size{Width: 200, Height: 200}, 200, 100)
	if b.Origin.X != 0 || b.Origin.Y != 50 || b.Size.Width != 200 || b.Size.Height != 100 {
		t.Errorf("letterbox: got %+v, want (0,50) 200x100", b)
	}
	// Zero picture or box returns empty bounds.
	if b := fitRect(core.Size{Width: 200, Height: 200}, 0, 100); b != (core.Bounds{}) {
		t.Errorf("zero pic: got %+v", b)
	}
	if b := fitRect(core.Size{}, 160, 100); b != (core.Bounds{}) {
		t.Errorf("zero box: got %+v", b)
	}
}

func TestMapPointer(t *testing.T) {
	box := core.Size{Width: 400, Height: 200}
	// 160x100 fits at x=[40,360], y=[0,200] (scale 2).
	cases := []struct {
		name   string
		pos    core.Point
		wx, wy int
	}{
		{"top-left", core.Point{X: 40, Y: 0}, 0, 0},
		{"center", core.Point{X: 200, Y: 100}, 80, 50},
		{"bottom-right", core.Point{X: 360, Y: 200}, 159, 99},
		{"left-bar-clamped", core.Point{X: 10, Y: 50}, 0, 25},
		{"right-bar-clamped", core.Point{X: 395, Y: 150}, 159, 75},
	}
	for _, tc := range cases {
		x, y, ok := mapPointer(tc.pos, fitRect(box, 160, 100), 160, 100)
		if !ok || x != tc.wx || y != tc.wy {
			t.Errorf("%s: got (%d,%d,%v), want (%d,%d,true)", tc.name, x, y, ok, tc.wx, tc.wy)
		}
	}
	if _, _, ok := mapPointer(core.Point{X: 10, Y: 10}, fitRect(box, 0, 0), 0, 0); ok {
		t.Error("expected ok=false with empty picture")
	}
}

func TestFramePoolCommitLifecycle(t *testing.T) {
	var fs frameStore
	mk := func(r byte) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 16, 16))
		img.Pix[0] = r
		return img
	}

	// Push frame 1 and present it: becomes shown, nothing retired yet.
	fs.pushPicture(mk(1))
	img1, changed := fs.present()
	if !changed || img1 == nil || img1.Pix[0] != 1 {
		t.Fatalf("first present: changed=%v img=%v", changed, img1)
	}
	if fs.retired != nil || len(fs.free) != 0 {
		t.Fatalf("after first present: retired=%v free=%d", fs.retired, len(fs.free))
	}

	// Push frames 2 and 3 before the next display frame: frame 2 is overwritten
	// without blocking, and only frame 3 is presented.
	fs.pushPicture(mk(2))
	fs.pushPicture(mk(3))
	img3, changed := fs.present()
	if !changed || img3 == nil || img3.Pix[0] != 3 {
		t.Fatalf("second present: changed=%v img=%v", changed, img3)
	}
	// Frame 1 is retired (waiting for commit to finish), NOT yet in free!
	if fs.retired == nil || fs.retired.img != img1 {
		t.Fatalf("expected img1 retired until next display frame")
	}
	for _, f := range fs.free {
		if f.img == img1 {
			t.Fatal("img1 returned to pool before next display frame commit")
		}
	}

	// On the next display frame, img1 is returned to the pool even with no new frame.
	same, changed := fs.present()
	if changed || same != img3 {
		t.Fatalf("idle present: changed=%v same=%v", changed, same)
	}
	if fs.retired != nil {
		t.Fatal("retired frame was not returned after commit")
	}
	if fs.total > framePoolLimit {
		t.Fatalf("pool allocated %d buffers, limit %d", fs.total, framePoolLimit)
	}

	fs.detach()
	if fs.shown != nil || fs.retired != nil {
		t.Fatal("detach did not release shown and retired frames")
	}
	if img, changed := fs.present(); !changed || img != img3 {
		t.Fatal("the next view does not start with the newest picture")
	}
}

// TestSessionPicture reads the newest picture while a view shows it and
// after the session ended and the view went.
func TestSessionPicture(t *testing.T) {
	s, peer := connectPipe(t, &fakeDecoders{codecs: []string{"h264"}}, Config{Width: 400, Height: 200, Scale: 1})
	if img := s.Picture(); img != nil {
		t.Fatalf("a picture of %v before the first", img.Rect)
	}
	var open *core.Signal[bool]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		open = core.NewSignal(cx, true)
		return core.Show{When: open.Get, Then: func(*core.Scope) core.Node {
			return View{Session: s, TestID: "remote", Style: core.Style{Width: core.Pt(400), Height: core.Pt(200)}}
		}}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	size := image.Pt(160, 100)
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		img := s.Picture()
		return img != nil && img.Rect.Size() == size
	})
	s.Close()
	open.Set(false)
	app.Settle()
	if img := s.Picture(); img == nil || img.Rect.Size() != size {
		t.Fatalf("the last picture of an ended session is %v", img)
	}
}

func TestViewPresentsPictureAndCursor(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

	// Send a 160x100 keyframe and a 10x10 semi-transparent cursor with hot spot (2, 3).
	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	cursorPixels := make([]byte, 10*10*4)
	for i := 0; i < len(cursorPixels); i += 4 {
		cursorPixels[i], cursorPixels[i+1], cursorPixels[i+2], cursorPixels[i+3] = 200, 100, 50, 128
	}
	peer.conn.Send(&wire.CursorShape{Width: 10, Height: 10, HotX: 2, HotY: 3, Pixels: cursorPixels})
	peer.conn.Send(&wire.CursorPosition{X: 80, Y: 50, Visible: true})

	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		s.frames.mu.Lock()
		shown := s.frames.shown != nil && s.frames.cursorVisible
		s.frames.mu.Unlock()
		return shown
	})

	// Verify premultiplication of straight RGBA cursor pixels.
	c := s.frames.cursor()
	if c.img == nil || c.img.Pix[0] != 100 || c.img.Pix[1] != 50 || c.img.Pix[2] != 25 || c.img.Pix[3] != 128 {
		t.Fatalf("cursor premultiplied pixel = %v, want [100 50 25 128]", c.img.Pix[:4])
	}

	// Verify fitted cursor bounds: picture is 320x200 at (40,0) (scale 2).
	// Cursor at (80,50) with hot (2,3) -> top-left at pic pixel (78,47) -> view (40+156, 94) = (196, 94), size 20x20.
	pic := fitRect(core.Size{Width: 400, Height: 200}, 160, 100)
	cb := cursorBounds(pic, 160, 100, c)
	if cb.Origin.X != 196 || cb.Origin.Y != 94 || cb.Size.Width != 20 || cb.Size.Height != 20 {
		t.Errorf("cursor bounds = %+v, want (196,94) 20x20", cb)
	}

	// Verify the root view hides the local OS cursor once a remote cursor shape is present.
	v := app.Find("id:remote")
	if v.Style.Cursor != core.CursorNone {
		t.Errorf("root cursor = %v, want CursorNone", v.Style.Cursor)
	}
}

func TestViewPointerAndWheelMapping(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

	// Picture 160x100 fits into 400x200 at x=[40, 360], y=[0, 200] (scale 2).
	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		s.frames.mu.Lock()
		ok := s.frames.shown != nil
		s.frames.mu.Unlock()
		return ok
	})

	// Click at view (200, 100) -> picture center (80, 50) with left button.
	app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
	p := nextMsg[*wire.Pointer](t, peer.received)
	if p.X != 80 || p.Y != 50 || p.Buttons != wire.ButtonLeft {
		t.Errorf("mouse down = %+v, want (80,50) left", p)
	}

	// Drag into the left black bar (10, 40) -> clamped to x=0, y=20 with left held.
	app.HoverAt("id:remote", core.Point{X: 10, Y: 40})
	p = nextMsg[*wire.Pointer](t, peer.received)
	if p.X != 0 || p.Y != 20 || p.Buttons != wire.ButtonLeft {
		t.Errorf("mouse drag = %+v, want (0,20) left", p)
	}

	// Release left button at (360, 200) -> clamped to (159, 99), buttons=0.
	app.MouseUpAt("id:remote", core.Point{X: 360, Y: 200}, core.MouseButtonLeft)
	p = nextMsg[*wire.Pointer](t, peer.received)
	if p.X != 159 || p.Y != 99 || p.Buttons != 0 {
		t.Errorf("mouse up = %+v, want (159,99) none", p)
	}

	// Wheel: Delta(50, 100) -> +60 right, -120 (scroll down = negative dy).
	app.Wheel("id:remote", core.Point{X: 50, Y: 100}, core.Modifiers{})
	w := nextMsg[*wire.Wheel](t, peer.received)
	if w.DX != 60 || w.DY != -120 {
		t.Errorf("wheel = %+v, want (60,-120)", w)
	}
}

func TestViewKeyboardHIDAndText(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

	app.Focus("id:remote")

	app.KeyCodeDown("KeyA")
	k := nextMsg[*wire.Key](t, peer.received)
	if k.Usage != 0x04 || !k.Down {
		t.Errorf("KeyA down = %+v, want usage 0x04 down", k)
	}

	app.KeyCodeUp("KeyA")
	k = nextMsg[*wire.Key](t, peer.received)
	if k.Usage != 0x04 || k.Down {
		t.Errorf("KeyA up = %+v, want usage 0x04 up", k)
	}

	app.KeyCodeDown("ShiftRight")
	k = nextMsg[*wire.Key](t, peer.received)
	if k.Usage != 0xe5 || !k.Down {
		t.Errorf("ShiftRight down = %+v, want usage 0xe5 down", k)
	}
	app.KeyCodeUp("ShiftRight")
	k = nextMsg[*wire.Key](t, peer.received)
	if k.Usage != 0xe5 || k.Down {
		t.Errorf("ShiftRight up = %+v, want usage 0xe5 up", k)
	}

	// Non-ASCII text with no physical Code goes through Text.
	app.KeyDown("é")
	txt := nextMsg[*wire.Text](t, peer.received)
	if txt.Text != "é" {
		t.Errorf("text = %q, want %q", txt.Text, "é")
	}
}

func TestViewResizeSettles(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{FlexGrow: 1},
		}
	}, nsgotest.Size(400, 200))

	// Rapid resizes within resizeSettleDelay must coalesce into a single View message.
	app.Resize(500, 300)
	app.Advance(100 * time.Millisecond)
	app.Resize(600, 350)
	app.Advance(100 * time.Millisecond)
	app.Resize(800, 450)
	app.Advance(100 * time.Millisecond)

	// Nothing sent yet before settle delay elapses.
	select {
	case m := <-peer.received:
		if _, ok := m.(*wire.View); ok {
			t.Fatalf("unexpected View before resize settled: %+v", m)
		}
	default:
	}

	// Advance past settle delay: only 800x450@1 should be sent.
	app.Advance(resizeSettleDelay)
	v := nextMsg[*wire.View](t, peer.received)
	if v.Width != 800 || v.Height != 450 || math.Abs(float64(v.Scale)-1) > 1e-6 {
		t.Errorf("settled resize = %+v, want 800x450@1", v)
	}

	// Changing PixelRatio to 2x sends physical pixels 1600x900@2 once settled.
	app.SetEnvironment(core.Environment{PixelRatio: 2})
	app.Advance(resizeSettleDelay)
	v = nextMsg[*wire.View](t, peer.received)
	if v.Width != 1600 || v.Height != 900 || math.Abs(float64(v.Scale)-2) > 1e-6 {
		t.Errorf("scale resize = %+v, want 1600x900@2", v)
	}
}

func TestKeyframeRequestOnFailureAndDrop(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipe(t, dec, Config{Width: 64, Height: 64, Scale: 1})

	// Non-keyframe while waiting for initial keyframe triggers KeyframeRequest.
	peer.conn.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Key: false, Data: []byte{1}})
	nextMsg[*wire.KeyframeRequest](t, peer.received)

	// Send keyframe -> decodes cleanly.
	peer.conn.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Key: true, Data: []byte{2}})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, changed := s.frames.present(); changed {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Fail next decode -> decoder must be flushed and KeyframeRequest sent.
	dec.failNext.Store(true)
	peer.conn.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Key: false, Data: []byte{3}})
	nextMsg[*wire.KeyframeRequest](t, peer.received)
	if dec.flushes.Load() == 0 {
		t.Error("decoder Flush was not called after decode failure")
	}

	// Subsequent non-keyframe is skipped; next keyframe recovers.
	peer.conn.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Key: false, Data: []byte{4}})
	peer.conn.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Key: true, Data: []byte{5}})
	recovered := false
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, changed := s.frames.present(); changed {
			recovered = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !recovered {
		t.Fatal("session did not recover after keyframe")
	}
}

func isInputMsg(m wire.Message) bool {
	switch m.(type) {
	case *wire.Pointer, *wire.PointerDelta, *wire.Key, *wire.Text, *wire.Wheel:
		return true
	}
	return false
}

func nextInput(t *testing.T, ch <-chan wire.Message) wire.Message {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-ch:
			if isInputMsg(m) {
				return m
			}
		case <-deadline:
			t.Fatal("timed out waiting for input message")
			return nil
		}
	}
}

func expectNoInput(t *testing.T, ch <-chan wire.Message, wait time.Duration) {
	t.Helper()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case m := <-ch:
			if isInputMsg(m) {
				t.Fatalf("unexpected input message: %T %+v", m, m)
			}
		case <-timer.C:
			return
		}
	}
}

func expectKey(t *testing.T, ch <-chan wire.Message, usage uint16, down bool) {
	t.Helper()
	m := nextInput(t, ch)
	k, ok := m.(*wire.Key)
	if !ok {
		t.Fatalf("got %T %+v, want *wire.Key{Usage:%#x Down:%v}", m, m, usage, down)
	}
	if k.Usage != usage || k.Down != down {
		t.Fatalf("got Key{Usage:%#x Down:%v}, want Key{Usage:%#x Down:%v}", k.Usage, k.Down, usage, down)
	}
}

func expectPointer(t *testing.T, ch <-chan wire.Message, x, y int32, buttons wire.Buttons) {
	t.Helper()
	m := nextInput(t, ch)
	p, ok := m.(*wire.Pointer)
	if !ok {
		t.Fatalf("got %T %+v, want *wire.Pointer{X:%d Y:%d Buttons:%d}", m, m, x, y, buttons)
	}
	if p.X != x || p.Y != y || p.Buttons != buttons {
		t.Fatalf("got Pointer{X:%d Y:%d Buttons:%d}, want Pointer{X:%d Y:%d Buttons:%d}", p.X, p.Y, p.Buttons, x, y, buttons)
	}
}

func expectWheel(t *testing.T, ch <-chan wire.Message, dx, dy int32) {
	t.Helper()
	m := nextInput(t, ch)
	w, ok := m.(*wire.Wheel)
	if !ok {
		t.Fatalf("got %T %+v, want *wire.Wheel{DX:%d DY:%d}", m, m, dx, dy)
	}
	if w.DX != dx || w.DY != dy {
		t.Fatalf("got Wheel{DX:%d DY:%d}, want Wheel{DX:%d DY:%d}", w.DX, w.DY, dx, dy)
	}
}

func startViewWithPicture(t *testing.T, env core.Environment, set ...func(*View)) (*nsgotest.App, *Session, *wirePeer) {
	t.Helper()
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		v := View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
		}
		for _, f := range set {
			f(&v)
		}
		return v
	}, nsgotest.Size(400, 200), nsgotest.Environment(env))

	// Picture 160x100 fits into 400x200 at x=[40, 360], y=[0, 200] (scale 2).
	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		s.frames.mu.Lock()
		ok := s.frames.shown != nil
		s.frames.mu.Unlock()
		return ok
	})
	return app, s, peer
}

func TestViewDesktopMouseClickAndDragIgnoreSynthesizedTouch(t *testing.T) {
	for _, os := range []core.OS{core.OSMacOS, core.OSWindows, core.OSLinux} {
		t.Run(string(os), func(t *testing.T) {
			app, _, peer := startViewWithPicture(t, core.Environment{OS: os, Idiom: core.IdiomDesktop})

			// Single left click plus any mouse-synthesized OnTouch (ID 0)
			// must send only one press and one release (no double click).
			app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
			expectPointer(t, peer.received, 80, 50, wire.ButtonLeft)
			app.MouseUpAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
			expectPointer(t, peer.received, 80, 50, 0)
			if os == core.OSMacOS {
				// macOS leaves OnTouch nil so neither touches nor mouse-synthesized
				// touches reach the view.
				app.Touch("id:remote", core.Point{X: 200, Y: 100}).Lift()
			} else {
				// PressAt dispatches TouchStart/TouchEnd with finger ID 0.
				app.PressAt("id:remote", core.Point{X: 200, Y: 100})
			}
			expectNoInput(t, peer.received, 50*time.Millisecond)

			// Dragging with mouse plus mouse-synthesized ID 0 touch moves past
			// touchSlop must not reset buttons mid-drag or send extra clicks.
			app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
			expectPointer(t, peer.received, 80, 50, wire.ButtonLeft)

			app.DragAt("id:remote", core.Point{X: 200, Y: 100}, core.Point{X: 40, Y: 0})
			expectNoInput(t, peer.received, 50*time.Millisecond)

			app.HoverAt("id:remote", core.Point{X: 240, Y: 100})
			expectPointer(t, peer.received, 100, 50, wire.ButtonLeft)

			app.MouseUpAt("id:remote", core.Point{X: 240, Y: 100}, core.MouseButtonLeft)
			expectPointer(t, peer.received, 100, 50, 0)
			expectNoInput(t, peer.received, 50*time.Millisecond)
		})
	}
}

func TestFilterDesktopTouches(t *testing.T) {
	// Mouse-only event (ID 0) is dropped.
	if _, ok := filterDesktopTouches(core.TouchEvent{
		Phase:   core.TouchStart,
		Touches: []core.Touch{{ID: 0, Changed: true}},
	}); ok {
		t.Error("mouse-only touch event should be ignored")
	}

	// Real touch only (ID 1) is preserved.
	realOnly := core.TouchEvent{
		Phase:   core.TouchStart,
		Touches: []core.Touch{{ID: 1, Changed: true}},
	}
	if got, ok := filterDesktopTouches(realOnly); !ok || len(got.Touches) != 1 || got.Touches[0].ID != 1 {
		t.Errorf("real-only = (%+v, %v), want 1 touch ID 1", got, ok)
	}

	// Mouse changing while a real finger stays stationary is dropped.
	if _, ok := filterDesktopTouches(core.TouchEvent{
		Phase: core.TouchEnd,
		Touches: []core.Touch{
			{ID: 1, Changed: false},
			{ID: 0, Changed: true},
		},
	}); ok {
		t.Error("event where only mouse ID 0 changed should be ignored")
	}

	// Real finger changing while mouse is down strips ID 0 and keeps ID 1.
	got, ok := filterDesktopTouches(core.TouchEvent{
		Phase: core.TouchMove,
		Touches: []core.Touch{
			{ID: 0, Changed: false},
			{ID: 1, Changed: true},
		},
	})
	if !ok || len(got.Touches) != 1 || got.Touches[0].ID != 1 || !got.Touches[0].Changed {
		t.Errorf("mixed touch = (%+v, %v), want only changed touch ID 1", got, ok)
	}
}

func TestViewTouchTapByPlatform(t *testing.T) {
	// Windows and Linux real touchscreen fingers (ID >= 1) still tap-click.
	for _, os := range []core.OS{core.OSWindows, core.OSLinux} {
		t.Run(string(os)+"_touchscreen", func(t *testing.T) {
			app, _, peer := startViewWithPicture(t, core.Environment{OS: os, Idiom: core.IdiomDesktop})
			f := app.Touch("id:remote", core.Point{X: 200, Y: 100})
			if f.ID() != 1 {
				t.Fatalf("touch finger ID = %d, want 1", f.ID())
			}
			f.Lift()

			expectPointer(t, peer.received, 80, 50, 0)
			expectPointer(t, peer.received, 80, 50, wire.ButtonLeft)
			expectPointer(t, peer.received, 80, 50, 0)
			expectNoInput(t, peer.received, 50*time.Millisecond)
		})
	}

	// iOS and Android keep all touches, including ID 0, unchanged.
	for _, os := range []core.OS{core.OSIOS, core.OSAndroid} {
		t.Run(string(os)+"_tap_id0", func(t *testing.T) {
			app, _, peer := startViewWithPicture(t, core.Environment{OS: os, Idiom: core.IdiomPhone})
			app.PressAt("id:remote", core.Point{X: 200, Y: 100})

			expectPointer(t, peer.received, 80, 50, 0)
			expectPointer(t, peer.received, 80, 50, wire.ButtonLeft)
			expectPointer(t, peer.received, 80, 50, 0)
			expectNoInput(t, peer.received, 50*time.Millisecond)
		})
	}
}

// TestViewTrackpad moves the server's pointer from where it is and clicks
// there, wherever the finger is, and shows it large enough to follow.
func TestViewTrackpad(t *testing.T) {
	on := true
	app, _, peer := startViewWithPicture(t, core.Environment{OS: core.OSIOS, Idiom: core.IdiomPhone}, func(v *View) {
		v.Trackpad = func() bool { return on }
	})
	peer.conn.Send(&wire.CursorShape{Width: 4, Height: 4, Pixels: bytes.Repeat([]byte{0, 0, 0, 255}, 16)})
	peer.conn.Send(&wire.CursorPosition{X: 80, Y: 50, Visible: true})
	// The hot spot is the image's corner: 80,50 of the picture is 200,100.
	at := func(x, y, size core.Points) {
		t.Helper()
		app.WaitUntil(2*time.Second, func() bool {
			app.Advance(16 * time.Millisecond)
			c := app.FindMounted("id:remote-cursor")
			return c.Frame.Origin == core.Point{X: x, Y: y} && c.Frame.Size == core.Size{Width: size, Height: size}
		})
	}
	at(200, 100, padCursor)

	f := app.Touch("id:remote", core.Point{X: 60, Y: 40})
	f.Move(core.Point{X: 80, Y: 40})
	expectPointer(t, peer.received, 90, 50, 0)
	at(220, 100, padCursor) // before the server says so
	f.Lift()
	app.Touch("id:remote", core.Point{X: 300, Y: 180}).Lift()
	expectPointer(t, peer.received, 90, 50, wire.ButtonLeft)
	expectPointer(t, peer.received, 90, 50, 0)

	// The pointer stops at the picture's edge.
	f = app.Touch("id:remote", core.Point{X: 0, Y: 0})
	f.Move(core.Point{X: 390, Y: 190})
	expectPointer(t, peer.received, 159, 99, 0)
	f.Lift()

	// Moved at the computer, it starts from there.
	peer.conn.Send(&wire.CursorPosition{X: 10, Y: 10, Visible: true})
	app.Advance(padLead + 100*time.Millisecond)
	at(60, 20, padCursor)

	on = false
	app.Touch("id:remote", core.Point{X: 200, Y: 100}).Lift()
	expectPointer(t, peer.received, 80, 50, 0)
	expectPointer(t, peer.received, 80, 50, wire.ButtonLeft)
}

func TestKeepInView(t *testing.T) {
	box := core.Size{Width: 400, Height: 200}
	pic := core.Bounds{Origin: core.Point{X: -100, Y: -50}, Size: core.Size{Width: 800, Height: 400}}
	for _, c := range []struct{ at, want core.Point }{
		{core.Point{X: 200, Y: 100}, core.Point{X: -100, Y: -50}},
		{core.Point{X: 370, Y: 100}, core.Point{X: -150, Y: -50}},
		{core.Point{X: 30, Y: 190}, core.Point{X: -50, Y: -80}},
	} {
		if got := keepInView(box, pic, c.at); got != c.want {
			t.Errorf("the picture goes to %v for a pointer at %v, want %v", got, c.at, c.want)
		}
	}
}

func TestViewModifierCombinations(t *testing.T) {
	t.Run("hidUsage_uppercase_fallback", func(t *testing.T) {
		if got := hidUsage(core.KeyEvent{Key: "A", Modifiers: core.Modifiers{Shift: true}}); got != 0x04 {
			t.Errorf("hidUsage(A) = %#x, want 0x04", got)
		}
		if got := hidUsage(core.KeyEvent{Key: "C", Modifiers: core.Modifiers{Shift: true}}); got != 0x06 {
			t.Errorf("hidUsage(C) = %#x, want 0x06", got)
		}
	})

	t.Run("chords_without_prior_modifier_keydown", func(t *testing.T) {
		app, _, peer := startViewWithPicture(t, core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop})

		// Ctrl+C without a prior Control KeyDown presses ControlLeft before C.
		app.Key("ctrl+c")
		expectKey(t, peer.received, 0xe0, true)
		expectKey(t, peer.received, 0x06, true)
		expectKey(t, peer.received, 0x06, false)

		// Plain A clears the stale ControlLeft before pressing A.
		app.Key("a")
		expectKey(t, peer.received, 0xe0, false)
		expectKey(t, peer.received, 0x04, true)
		expectKey(t, peer.received, 0x04, false)

		// Meta+C, Shift+A, Alt+F4 reconcile modifiers in turn.
		app.Key("meta+c")
		expectKey(t, peer.received, 0xe3, true)
		expectKey(t, peer.received, 0x06, true)
		expectKey(t, peer.received, 0x06, false)

		app.Key("shift+a")
		expectKey(t, peer.received, 0xe3, false)
		expectKey(t, peer.received, 0xe1, true)
		expectKey(t, peer.received, 0x04, true)
		expectKey(t, peer.received, 0x04, false)

		app.Key("alt+f4")
		expectKey(t, peer.received, 0xe1, false)
		expectKey(t, peer.received, 0xe2, true)
		expectKey(t, peer.received, 0x3d, true)
		expectKey(t, peer.received, 0x3d, false)

		// Subsequent KeyUp/KeyDown without Alt releases AltLeft.
		app.Key("escape")
		expectKey(t, peer.received, 0xe2, false)
		expectKey(t, peer.received, 0x29, true)
		expectKey(t, peer.received, 0x29, false)
		expectNoInput(t, peer.received, 50*time.Millisecond)
	})

	t.Run("modifier_held_before_focus", func(t *testing.T) {
		dec := &fakeDecoders{codecs: []string{"h264"}}
		s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})
		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			return core.View{
				Children: []core.Node{
					core.View{
						TestID:    "other",
						Focusable: func() bool { return true },
						OnKeyDown: func(core.KeyEvent) bool { return true },
						Style:     core.Style{Width: core.Pt(10), Height: core.Pt(10)},
					},
					View{
						Session: s,
						TestID:  "remote",
						Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
					},
				},
			}
		}, nsgotest.Size(400, 210), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

		// Hold Control while another view has focus so View misses its KeyDown.
		app.Focus("id:other")
		app.KeyDown("ctrl")
		expectNoInput(t, peer.received, 20*time.Millisecond)

		// Focus View and press KeyC: View syncs ControlLeft before KeyC.
		app.Focus("id:remote")
		app.KeyCodeDown("KeyC")
		app.KeyCodeUp("KeyC")
		expectKey(t, peer.received, 0xe0, true)
		expectKey(t, peer.received, 0x06, true)
		expectKey(t, peer.received, 0x06, false)

		// Release Control (delivered to id:other, which received its KeyDown)
		// and press KeyA on View: View releases ControlLeft before KeyA.
		app.KeyUp("ctrl")
		app.KeyCodeDown("KeyA")
		app.KeyCodeUp("KeyA")
		expectKey(t, peer.received, 0xe0, false)
		expectKey(t, peer.received, 0x04, true)
		expectKey(t, peer.received, 0x04, false)
		expectNoInput(t, peer.received, 50*time.Millisecond)
	})

	t.Run("right_side_modifiers_do_not_duplicate_left", func(t *testing.T) {
		app, _, peer := startViewWithPicture(t, core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop})

		for _, tc := range []struct {
			code  string
			usage uint16
		}{
			{"ControlRight", 0xe4},
			{"ShiftRight", 0xe5},
			{"AltRight", 0xe6},
			{"MetaRight", 0xe7},
		} {
			app.KeyCodeDown(tc.code)
			expectKey(t, peer.received, tc.usage, true)

			app.KeyCodeDown("KeyA")
			expectKey(t, peer.received, 0x04, true)

			app.KeyCodeUp("KeyA")
			expectKey(t, peer.received, 0x04, false)

			app.KeyCodeUp(tc.code)
			expectKey(t, peer.received, tc.usage, false)
			expectNoInput(t, peer.received, 20*time.Millisecond)
		}
	})

	t.Run("modifier_click_and_wheel", func(t *testing.T) {
		app, _, peer := startViewWithPicture(t, core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop})

		// Cmd+Click presses MetaLeft before pointer down, keeps it across
		// modified mouse up, and releases it on an unmodified mouse move.
		app.MouseDownAtWith("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft, core.Modifiers{Platform: true})
		expectKey(t, peer.received, 0xe3, true)
		expectPointer(t, peer.received, 80, 50, wire.ButtonLeft)

		app.MouseUpAtWith("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft, core.Modifiers{Platform: true})
		expectPointer(t, peer.received, 80, 50, 0)

		app.HoverAt("id:remote", core.Point{X: 240, Y: 100})
		expectKey(t, peer.received, 0xe3, false)
		expectPointer(t, peer.received, 100, 50, 0)

		// Shift+Click where Shift is released before mouse up releases ShiftLeft.
		app.MouseDownAtWith("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft, core.Modifiers{Shift: true})
		expectKey(t, peer.received, 0xe1, true)
		expectPointer(t, peer.received, 80, 50, wire.ButtonLeft)

		app.MouseUpAtWith("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft, core.Modifiers{})
		expectKey(t, peer.received, 0xe1, false)
		expectPointer(t, peer.received, 80, 50, 0)

		// Ctrl+Wheel presses ControlLeft before wheel and releases it on unmodified wheel.
		app.Wheel("id:remote", core.Point{X: 0, Y: 100}, core.Modifiers{Control: true})
		expectKey(t, peer.received, 0xe0, true)
		expectWheel(t, peer.received, 0, -120)

		app.Wheel("id:remote", core.Point{X: 0, Y: -100}, core.Modifiers{})
		expectKey(t, peer.received, 0xe0, false)
		expectWheel(t, peer.received, 0, 120)
		expectNoInput(t, peer.received, 50*time.Millisecond)
	})
}

func TestViewDesktopAutoFocus(t *testing.T) {
	for _, os := range []core.OS{core.OSMacOS, core.OSWindows, core.OSLinux} {
		t.Run(string(os), func(t *testing.T) {
			app, _, peer := startViewWithPicture(t, core.Environment{OS: os, Idiom: core.IdiomDesktop})
			app.KeyCodeDown("KeyA")
			app.KeyCodeUp("KeyA")
			expectKey(t, peer.received, 0x04, true)
			expectKey(t, peer.received, 0x04, false)
		})
	}
}

func TestViewLocalCursorVisibility(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

	// Initially no picture and no cursor: local cursor must remain visible.
	if got := app.Find("id:remote").Style.Cursor; got == core.CursorNone {
		t.Fatalf("initial cursor = %v, want local cursor visible", got)
	}

	// Cursor shape + visible position arrive BEFORE any picture frame:
	// remote cursor cannot draw yet, so local cursor must stay visible.
	cursorPixels := make([]byte, 4*4*4)
	for i := 3; i < len(cursorPixels); i += 4 {
		cursorPixels[i] = 255
	}
	peer.conn.Send(&wire.CursorShape{Width: 4, Height: 4, HotX: 0, HotY: 0, Pixels: cursorPixels})
	peer.conn.Send(&wire.CursorPosition{X: 20, Y: 20, Visible: true})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		return s.frames.cursor().visible
	})
	app.Advance(16 * time.Millisecond)
	if got := app.Find("id:remote").Style.Cursor; got == core.CursorNone {
		t.Fatalf("cursor before first picture = %v, want local cursor visible", got)
	}

	// Once a picture frame arrives, remote cursor is drawable -> hide local cursor.
	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		return app.Find("id:remote").Style.Cursor == core.CursorNone
	})

	// When the server hides the cursor (e.g. typing, secure desktop), restore local cursor.
	peer.conn.Send(&wire.CursorPosition{X: 20, Y: 20, Visible: false})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		return app.Find("id:remote").Style.Cursor != core.CursorNone
	})

	// When the server shows the cursor again, hide local cursor again.
	peer.conn.Send(&wire.CursorPosition{X: 25, Y: 25, Visible: true})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		return app.Find("id:remote").Style.Cursor == core.CursorNone
	})
}

func TestViewPictureScale(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	// Initial connect matches 400x200pt @ PixelRatio 2, PictureScale 1 -> 800x400@2.
	s, peer := connectPipe(t, dec, Config{Width: 800, Height: 400, Scale: 2})

	var picScale *core.Signal[float64]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		picScale = core.NewSignal(cx, 1.0)
		return View{
			Session:      s,
			PictureScale: picScale.Get,
			TestID:       "remote",
			Style:        core.Style{FlexGrow: 1},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop, PixelRatio: 2}))

	// Changing PictureScale while box size is unchanged must send Resize immediately
	// without waiting for resizeSettleDelay.
	app.Post(func() { picScale.Set(2.0) })
	app.Settle()
	v := nextMsg[*wire.View](t, peer.received)
	if v.Width != 400 || v.Height != 200 || math.Abs(float64(v.Scale)-2) > 1e-6 {
		t.Errorf("PictureScale=2 resize = %+v, want 400x200@2", v)
	}

	// Non-positive PictureScale falls back to 1.0 immediately.
	app.Post(func() { picScale.Set(0) })
	app.Settle()
	v = nextMsg[*wire.View](t, peer.received)
	if v.Width != 800 || v.Height != 400 || math.Abs(float64(v.Scale)-2) > 1e-6 {
		t.Errorf("PictureScale=0 resize = %+v, want 800x400@2", v)
	}

	// Fractional PictureScale rounds to nearest integer, keeping Scale=2.
	app.Post(func() { picScale.Set(1.5) })
	app.Settle()
	v = nextMsg[*wire.View](t, peer.received)
	if v.Width != 533 || v.Height != 267 || math.Abs(float64(v.Scale)-2) > 1e-6 {
		t.Errorf("PictureScale=1.5 resize = %+v, want 533x267@2", v)
	}

	// Box resize still uses resizeSettleDelay and divides by the active PictureScale (1.5).
	app.Resize(600, 300)
	app.Advance(100 * time.Millisecond)
	select {
	case m := <-peer.received:
		if _, ok := m.(*wire.View); ok {
			t.Fatalf("unexpected View before box resize settled: %+v", m)
		}
	default:
	}
	app.Advance(resizeSettleDelay)
	v = nextMsg[*wire.View](t, peer.received)
	// 600*2/1.5 = 800, 300*2/1.5 = 400.
	if v.Width != 800 || v.Height != 400 || math.Abs(float64(v.Scale)-2) > 1e-6 {
		t.Errorf("settled box resize with PictureScale=1.5 = %+v, want 800x400@2", v)
	}
}

func TestViewInvertScroll(t *testing.T) {
	t.Run("nil_keeps_default_direction", func(t *testing.T) {
		app, _, peer := startViewWithPicture(t, core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop})

		app.Wheel("id:remote", core.Point{X: 50, Y: 100}, core.Modifiers{})
		expectWheel(t, peer.received, 60, -120)

		app.Wheel("id:remote", core.Point{X: -25, Y: -50}, core.Modifiers{})
		expectWheel(t, peer.received, -30, 60)
	})

	t.Run("dynamic_signal_toggle", func(t *testing.T) {
		dec := &fakeDecoders{codecs: []string{"h264"}}
		s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})

		var invert *core.Signal[bool]
		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			invert = core.NewSignal(cx, false)
			return View{
				Session:      s,
				InvertScroll: invert.Get,
				TestID:       "remote",
				Style:        core.Style{Width: core.Pt(400), Height: core.Pt(200)},
			}
		}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

		// InvertScroll returning false keeps default wheel direction.
		app.Wheel("id:remote", core.Point{X: 50, Y: 100}, core.Modifiers{})
		expectWheel(t, peer.received, 60, -120)

		// Toggle to true: both horizontal (dx) and vertical (dy) deltas are negated.
		app.Post(func() { invert.Set(true) })
		app.Settle()

		app.Wheel("id:remote", core.Point{X: 50, Y: 100}, core.Modifiers{})
		expectWheel(t, peer.received, -60, 120)

		app.Wheel("id:remote", core.Point{X: -25, Y: -50}, core.Modifiers{})
		expectWheel(t, peer.received, 30, -60)

		// Toggle back to false: restores default wheel direction.
		app.Post(func() { invert.Set(false) })
		app.Settle()

		app.Wheel("id:remote", core.Point{X: 50, Y: 100}, core.Modifiers{})
		expectWheel(t, peer.received, 60, -120)
	})
}

func TestViewWheelConsumption(t *testing.T) {
	t.Run("nil_session_declines", func(t *testing.T) {
		outerCalls := 0
		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			return core.View{
				Style: core.Style{Width: core.Pt(400), Height: core.Pt(200)},
				OnWheel: func(e core.WheelEvent) bool {
					outerCalls++
					return true
				},
				Children: []core.Node{
					View{
						TestID: "remote",
						Style:  core.Style{Width: core.Pt(400), Height: core.Pt(200)},
					},
				},
			}
		}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

		app.Wheel("id:remote", core.Point{X: 0, Y: 100}, core.Modifiers{})
		if outerCalls != 1 {
			t.Fatalf("outer OnWheel calls = %d, want 1", outerCalls)
		}
	})

	t.Run("active_session_consumes", func(t *testing.T) {
		dec := &fakeDecoders{codecs: []string{"h264"}}
		s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})

		outerCalls := 0
		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			return core.View{
				Style: core.Style{Width: core.Pt(400), Height: core.Pt(200)},
				OnWheel: func(e core.WheelEvent) bool {
					outerCalls++
					return true
				},
				Children: []core.Node{
					View{
						Session: s,
						TestID:  "remote",
						Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
					},
				},
			}
		}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

		app.Wheel("id:remote", core.Point{X: 0, Y: 100}, core.Modifiers{})
		expectWheel(t, peer.received, 0, -120)
		if outerCalls != 0 {
			t.Fatalf("outer OnWheel calls = %d, want 0", outerCalls)
		}
	})
}

func TestCursorBoundsAtHotspotAlignment(t *testing.T) {
	c := cursorSnapshot{width: 10, height: 12, hotX: 2, hotY: 3}

	// Pillarboxed 160x100 in 400x200 -> pic (40,0) 320x200 (scale 2x).
	pic := fitRect(core.Size{Width: 400, Height: 200}, 160, 100)
	// Interior point (200, 100) maps to pic pixel (80, 50) -> matches server cursorBounds.
	got := cursorBoundsAt(pic, 160, 100, c, core.Point{X: 200, Y: 100})
	want := cursorBounds(pic, 160, 100, cursorSnapshot{width: 10, height: 12, hotX: 2, hotY: 3, x: 80, y: 50})
	if got != want {
		t.Errorf("pillarbox interior: got %+v, want %+v", got, want)
	}
	// Left pillarbox bar clamps hotspot to left edge of pic (x=40).
	clamped := cursorBoundsAt(pic, 160, 100, c, core.Point{X: 5, Y: 100})
	if clamped.Origin.X != 36 || clamped.Origin.Y != 94 || clamped.Size.Width != 20 || clamped.Size.Height != 24 {
		t.Errorf("pillarbox clamped: got %+v, want (36,94) 20x24", clamped)
	}

	// Letterboxed 200x100 in 200x200 -> pic (0,50) 200x100 (scale 1x).
	lpic := fitRect(core.Size{Width: 200, Height: 200}, 200, 100)
	lclamped := cursorBoundsAt(lpic, 200, 100, c, core.Point{X: 80, Y: 10})
	if lclamped.Origin.X != 78 || lclamped.Origin.Y != 47 || lclamped.Size.Width != 10 || lclamped.Size.Height != 12 {
		t.Errorf("letterbox clamped: got %+v, want (78,47) 10x12", lclamped)
	}

	// Scaled picture (e.g. PictureScale=2 -> 80x50 stretched into 320x200, scale 4x).
	spic := fitRect(core.Size{Width: 400, Height: 200}, 80, 50)
	sgot := cursorBoundsAt(spic, 80, 50, c, core.Point{X: 200, Y: 100})
	if sgot.Origin.X != 192 || sgot.Origin.Y != 88 || sgot.Size.Width != 40 || sgot.Size.Height != 48 {
		t.Errorf("scaled picture: got %+v, want (192,88) 40x48", sgot)
	}
}

func TestViewLocalCursorTrackingAndFallback(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipeCaps(t, dec, Config{Width: 400, Height: 200, Scale: 1}, wire.CapPointerDelta)

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{
		OS: core.OSMacOS, Idiom: core.IdiomDesktop, CanLockPointer: true,
	}))

	// 160x100 fits at (40, 0) 320x200 (scale 2x).
	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	shape1 := make([]byte, 10*10*4)
	for i := 3; i < len(shape1); i += 4 {
		shape1[i] = 255
	}
	peer.conn.Send(&wire.CursorShape{Width: 10, Height: 10, HotX: 2, HotY: 3, Pixels: shape1})
	peer.conn.Send(&wire.CursorPosition{X: 20, Y: 15, Visible: true})

	// Before any local mouse move, cursorImg uses server-reported (20, 15) -> (40+18*2, 12*2) = (76, 24).
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		c := app.FindMounted("id:remote-cursor")
		return c != nil && c.Frame.Origin.X == 76 && c.Frame.Origin.Y == 24
	})

	// Move mouse locally to (200, 100) without any server CursorPosition echo:
	// cursorImg updates immediately to local position (200-2*2, 100-3*2) = (196, 94).
	app.HoverAt("id:remote", core.Point{X: 200, Y: 100})
	app.Settle()
	expectPointer(t, peer.received, 80, 50, 0)
	cur := app.FindMounted("id:remote-cursor")
	if cur.Frame != (core.Bounds{Origin: core.Point{X: 196, Y: 94}, Size: core.Size{Width: 20, Height: 20}}) {
		t.Fatalf("after local hover: frame=%+v, want (196,94) 20x20", cur.Frame)
	}

	// Stale server position echo must NOT pull the cursor back while local mouse is active.
	peer.conn.Send(&wire.CursorPosition{X: 30, Y: 25, Visible: true})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		c := s.frames.cursor()
		return c.x == 30 && c.y == 25
	})
	app.Advance(16 * time.Millisecond)
	cur = app.FindMounted("id:remote-cursor")
	if cur.Frame.Origin.X != 196 || cur.Frame.Origin.Y != 94 {
		t.Fatalf("stale server echo moved local cursor: origin=%+v, want (196,94)", cur.Frame.Origin)
	}

	// Server changes cursor shape & hotspot (12x14, hot 4,5): updates immediately at local (200, 100)
	// -> (200-4*2, 100-5*2) = (192, 90), size 24x28.
	shape2 := make([]byte, 12*14*4)
	for i := 3; i < len(shape2); i += 4 {
		shape2[i] = 255
	}
	peer.conn.Send(&wire.CursorShape{Width: 12, Height: 14, HotX: 4, HotY: 5, Pixels: shape2})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		c := app.FindMounted("id:remote-cursor")
		return c != nil && c.Frame == (core.Bounds{Origin: core.Point{X: 192, Y: 90}, Size: core.Size{Width: 24, Height: 28}})
	})

	// OnMouseLeave falls back to latest server-reported position (30, 25) with shape2 (hot 4,5):
	// (40 + (30-4)*2, (25-5)*2) = (92, 40).
	app.HoverOut()
	app.Settle()
	cur = app.FindMounted("id:remote-cursor")
	if cur.Frame.Origin.X != 92 || cur.Frame.Origin.Y != 40 {
		t.Fatalf("after OnMouseLeave: origin=%+v, want (92,40)", cur.Frame.Origin)
	}

	// Relative / locked pointer mode clears local tracking and keeps cursor hidden while locked.
	app.HoverAt("id:remote", core.Point{X: 200, Y: 100})
	expectPointer(t, peer.received, 80, 50, 0)
	app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonRight)
	expectPointer(t, peer.received, 80, 50, wire.ButtonRight)
	setRemoteCursor(t, app, s, peer, 80, 50, false)
	cur = app.FindMounted("id:remote-cursor")
	if cur.Frame.Size.Width != 0 || cur.Frame.Size.Height != 0 {
		t.Fatalf("while pointer locked: size=%+v, want 0x0", cur.Frame.Size)
	}
	// Moving while locked does not re-enable local cursor tracking.
	app.HoverAt("id:remote", core.Point{X: 300, Y: 150})
	app.PointerDelta(5, -3)
	expectDelta(t, peer.received, 5, -3, wire.ButtonRight)
	// Unlock by showing server cursor again at (50, 40): falls back to server (50, 40) -> (40+(50-4)*2, (40-5)*2) = (132, 70).
	setRemoteCursor(t, app, s, peer, 50, 40, true)
	cur = app.FindMounted("id:remote-cursor")
	if cur.Frame.Origin.X != 132 || cur.Frame.Origin.Y != 70 {
		t.Fatalf("after unlock: origin=%+v, want (132,70)", cur.Frame.Origin)
	}
}
