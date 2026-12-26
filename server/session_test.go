package server_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// fast heartbeats keep the tests that wait for them short.
var fast = wire.Heartbeats{Interval: 10 * time.Millisecond, Timeout: 150 * time.Millisecond}

func useHeartbeats(t *testing.T, hb wire.Heartbeats) {
	old := wire.DefaultHeartbeats
	wire.DefaultHeartbeats = hb
	t.Cleanup(func() { wire.DefaultHeartbeats = old })
}

// frame is a fake captured frame, numbered in capture order.
type frame struct {
	n, w, h int
	at      time.Time
}

func (f *frame) Size() (int, int) { return f.w, f.h }
func (f *frame) Time() time.Time  { return f.at }

// capturer delivers the frames a test sends it. When idle is set, Next
// signals it while waiting so a test can pause until the stream goroutine is
// no longer encoding or queueing frames.
type capturer struct {
	frames chan *frame
	idle   chan struct{}
}

func newCapturer() *capturer { return &capturer{frames: make(chan *frame, 16)} }

func (c *capturer) Next(ctx context.Context) (server.Frame, error) {
	for {
		select {
		case f := <-c.frames:
			return f, nil
		case c.idle <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// encoders make encoders whose units name the unit they reference, so the
// fake decoder fails as a real one does when one is missing.
type encoders struct {
	codecs []string
	size   int // bytes in each unit
	mu     sync.Mutex
	asked  []bool // the key argument of every Encode
	opened []string
	fail   error // what New answers, when set
	refuse error // what Encode answers, when set
	seq    uint32
}

func (e *encoders) Codecs() []string { return e.codecs }

func (e *encoders) New(codec string, w, h int) (server.Encoder, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.opened = append(e.opened, fmt.Sprintf("%s %dx%d", codec, w, h))
	if e.fail != nil {
		return nil, e.fail
	}
	return &encoder{e: e, first: true}, nil
}

func (e *encoders) keysAsked() (asked, total int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, k := range e.asked {
		if k {
			asked++
		}
	}
	return asked, len(e.asked)
}

type encoder struct {
	e     *encoders
	first bool
}

func (c *encoder) Encode(f server.Frame, key bool) ([]byte, bool, error) {
	e := c.e
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked = append(e.asked, key)
	if e.refuse != nil {
		return nil, false, e.refuse
	}
	key = key || c.first
	c.first = false
	e.seq++
	unit := make([]byte, max(e.size, 13))
	binary.BigEndian.PutUint32(unit, e.seq)
	binary.BigEndian.PutUint32(unit[4:], e.seq-1)
	if key {
		unit[8] = 1
	}
	binary.BigEndian.PutUint32(unit[9:], uint32(f.(*frame).n))
	return unit, key, nil
}

func (c *encoder) Close() error { return nil }

// decoders make decoders that return a 1×1 picture of the frame's number,
// and fail on a unit whose reference they did not decode, or as failNext
// says.
type decoders struct {
	codecs   []string
	failNext atomic.Bool
	failures atomic.Int64
	opened   atomic.Int64
}

func (d *decoders) Codecs() []string { return d.codecs }

func (d *decoders) New(string, int, int) (client.Decoder, error) {
	d.opened.Add(1)
	return &decoder{d: d}, nil
}

type decoder struct {
	d    *decoders
	last uint32
}

func (c *decoder) Decode(unit []byte) (image.Image, error) {
	seq, ref, key := binary.BigEndian.Uint32(unit), binary.BigEndian.Uint32(unit[4:]), unit[8] == 1
	if c.d.failNext.Swap(false) || !key && ref != c.last {
		c.d.failures.Add(1)
		c.last = 0
		return nil, errors.New("a missing reference")
	}
	c.last = seq
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	img.Pix[0] = byte(binary.BigEndian.Uint32(unit[9:]))
	return img, nil
}

func (c *decoder) Close() error { return nil }

// presenter records what the session shows; gate, when set, holds pictures
// back as a slow client would.
type presenter struct {
	pictures chan int
	cursor   chan string
	gate     chan struct{}
}

func newPresenter() *presenter {
	return &presenter{pictures: make(chan int, 1024), cursor: make(chan string, 64)}
}

func (p *presenter) Picture(img image.Image) {
	if p.gate != nil {
		<-p.gate
	}
	p.pictures <- int(img.(*image.Gray).Pix[0])
}

func (p *presenter) CursorShape(s client.CursorShape) {
	p.cursor <- fmt.Sprintf("shape %dx%d at %d,%d of %d bytes", s.Width, s.Height, s.HotX, s.HotY, len(s.Pixels))
}

func (p *presenter) CursorPosition(x, y int, visible bool) {
	p.cursor <- fmt.Sprintf("at %d,%d visible %v", x, y, visible)
}

type injector struct{ events chan string }

func (i *injector) Key(usage uint16, down bool) { i.events <- fmt.Sprintf("key %#x %v", usage, down) }
func (i *injector) Text(text string)            { i.events <- "text " + text }
func (i *injector) Pointer(x, y int, b server.Buttons) {
	i.events <- fmt.Sprintf("pointer %d,%d %d", x, y, b)
}
func (i *injector) Wheel(dx, dy int) { i.events <- fmt.Sprintf("wheel %d,%d", dx, dy) }

type display struct {
	follows  chan string
	restores atomic.Int64
}

func (d *display) Follow(w, h int, scale float64) error {
	d.follows <- fmt.Sprintf("%dx%d@%g", w, h, scale)
	return nil
}

func (d *display) Restore() error { d.restores.Add(1); return nil }

type cursor struct{ states chan server.CursorState }

func (c *cursor) Next(ctx context.Context) (server.CursorState, error) {
	select {
	case s := <-c.states:
		return s, nil
	case <-ctx.Done():
		return server.CursorState{}, ctx.Err()
	}
}

// fixture is a server and a client on fakes.
type fixture struct {
	capture  *capturer
	encoders *encoders
	injector *injector
	display  *display
	cursor   *cursor
	server   *server.Server
	decoders *decoders
	present  *presenter
	served   chan error
	cancel   context.CancelFunc
}

func newFixture() *fixture {
	f := &fixture{
		capture:  newCapturer(),
		encoders: &encoders{codecs: []string{"hevc", "h264"}},
		injector: &injector{events: make(chan string, 64)},
		display:  &display{follows: make(chan string, 16)},
		cursor:   &cursor{states: make(chan server.CursorState, 16)},
		decoders: &decoders{codecs: []string{"h264"}},
		present:  newPresenter(),
		served:   make(chan error, 1),
	}
	f.server = server.New(server.Config{
		Capturer: f.capture, Encoders: f.encoders, Injector: f.injector,
		Display: f.display, Cursor: f.cursor,
	})
	return f
}

// serve starts serving the server end of a pipe and returns the client's.
func (f *fixture) serve() net.Conn {
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	served := f.served
	go func() { served <- f.server.Serve(ctx, b) }()
	return a
}

func (f *fixture) connect(t *testing.T, stream net.Conn) *client.Session {
	t.Helper()
	s, err := client.Connect(stream, client.Config{
		Decoders: f.decoders, Presenter: f.present, Width: 1280, Height: 800, Scale: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func receive[T any](t *testing.T, c chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
		panic("unreachable")
	}
}

func (f *fixture) ended(t *testing.T) error {
	t.Helper()
	err := receive(t, f.served)
	if n := f.display.restores.Load(); n != 1 {
		t.Errorf("the display was restored %d times, want once", n)
	}
	return err
}

func TestSession(t *testing.T) {
	f := newFixture()
	s := f.connect(t, f.serve())
	if s.Codec() != "h264" {
		t.Errorf("codec %q, want the one both ends support", s.Codec())
	}
	if got := receive(t, f.display.follows); got != "1280x800@2" {
		t.Errorf("followed %s, want the handshake's view", got)
	}
	s.Resize(1920, 1200, 1.5)
	if got := receive(t, f.display.follows); got != "1920x1200@1.5" {
		t.Errorf("followed %s, want the new view", got)
	}

	for n := 1; n <= 3; n++ {
		f.capture.frames <- &frame{n: n, w: 64, h: 40, at: time.Now()}
		if got := receive(t, f.present.pictures); got != n {
			t.Errorf("presented frame %d, want %d", got, n)
		}
	}
	f.capture.frames <- &frame{n: 4, w: 96, h: 60, at: time.Now()}
	if got := receive(t, f.present.pictures); got != 4 {
		t.Errorf("presented frame %d after a resize, want 4", got)
	}
	if want := []string{"h264 64x40", "h264 96x60"}; fmt.Sprint(f.encoders.opened) != fmt.Sprint(want) {
		t.Errorf("encoders %q, want %q", f.encoders.opened, want)
	}
	if n := f.decoders.opened.Load(); n != 2 {
		t.Errorf("%d decoders, want one per picture size", n)
	}

	// One state at a time: a newer position replaces one still waiting.
	f.cursor.states <- server.CursorState{Shape: &server.CursorShape{Width: 2, Height: 2, HotX: 1, Pixels: make([]byte, 16)}, X: 5, Y: 6, Visible: true}
	for _, want := range []string{"shape 2x2 at 1,0 of 16 bytes", "at 5,6 visible true"} {
		if got := receive(t, f.present.cursor); got != want {
			t.Errorf("cursor %q, want %q", got, want)
		}
	}
	f.cursor.states <- server.CursorState{X: 7, Y: 8}
	if got, want := receive(t, f.present.cursor), "at 7,8 visible false"; got != want {
		t.Errorf("cursor %q, want %q", got, want)
	}

	s.Key(0x04, true)
	s.Text("é")
	s.Pointer(10, 20, client.ButtonLeft)
	s.Wheel(0, -120)
	s.Key(0x04, false)
	for _, want := range []string{"key 0x4 true", "text é", "pointer 10,20 1", "wheel 0,-120", "key 0x4 false"} {
		if got := receive(t, f.injector.events); got != want {
			t.Errorf("injected %q, want %q", got, want)
		}
	}

	s.Close()
	if err := f.ended(t); err != nil {
		t.Errorf("Serve after the client closed: %v", err)
	}
	if s.Err() != nil {
		t.Errorf("the closed session's error: %v", s.Err())
	}
}

type deltaInjector struct{ *injector }

func (d deltaInjector) PointerDelta(dx, dy int, b server.Buttons) {
	d.events <- fmt.Sprintf("delta %d,%d %d", dx, dy, b)
}

func TestPointerDelta(t *testing.T) {
	t.Run("injector_without_deltas", func(t *testing.T) {
		f := newFixture()
		s := f.connect(t, f.serve())
		if s.CanPointerDelta() {
			t.Error("the client may send deltas to a server whose injector takes none")
		}
		if err := s.PointerDelta(1, 2, 0); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("PointerDelta to a server without them: %v", err)
		}
		s.Close()
		f.ended(t)
	})

	t.Run("in_order_with_moves_and_buttons", func(t *testing.T) {
		f := newFixture()
		f.server = server.New(server.Config{
			Capturer: f.capture, Encoders: f.encoders, Injector: deltaInjector{f.injector},
			Display: f.display, Cursor: f.cursor,
		})
		s := f.connect(t, f.serve())
		if !s.CanPointerDelta() {
			t.Fatal("the server did not announce deltas")
		}
		s.Pointer(10, 20, client.ButtonRight)
		s.PointerDelta(-3, 4, client.ButtonRight)
		s.PointerDelta(0, 0, client.ButtonRight|client.ButtonLeft)
		s.PointerDelta(5, 0, client.ButtonLeft)
		s.Pointer(11, 20, 0)
		for _, want := range []string{"pointer 10,20 2", "delta -3,4 2", "delta 0,0 3", "delta 5,0 1", "pointer 11,20 0"} {
			if got := receive(t, f.injector.events); got != want {
				t.Errorf("injected %q, want %q", got, want)
			}
		}
		s.Close()
		if err := f.ended(t); err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
}

type releaseInjector struct{ *injector }

func (r releaseInjector) ReleaseAll() { r.events <- "release" }

// TestReleaseAll ends sessions while the client holds a modifier and the
// left button: the injector releases them after the last input, before
// Serve returns.
func TestReleaseAll(t *testing.T) {
	useHeartbeats(t, fast)
	for _, tc := range []struct {
		name string
		end  func(s *client.Session, stream net.Conn, l *link)
	}{
		{"closed", func(s *client.Session, _ net.Conn, _ *link) { s.Close() }},
		{"broken_stream", func(_ *client.Session, stream net.Conn, _ *link) { stream.Close() }},
		{"missed_heartbeats", func(_ *client.Session, _ net.Conn, l *link) { l.cut.Store(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.server = server.New(server.Config{
				Capturer: f.capture, Encoders: f.encoders, Injector: releaseInjector{f.injector},
				Display: f.display, Cursor: f.cursor,
			})
			stream := f.serve()
			l := newLink(stream)
			s := f.connect(t, l.client)
			s.Key(0xE0, true)
			s.Pointer(10, 20, client.ButtonLeft)
			for _, want := range []string{"key 0xe0 true", "pointer 10,20 1"} {
				if got := receive(t, f.injector.events); got != want {
					t.Errorf("injected %q, want %q", got, want)
				}
			}
			tc.end(s, stream, l)
			f.ended(t)
			select {
			case got := <-f.injector.events:
				if got != "release" {
					t.Errorf("injected %q as the session ended, want the release", got)
				}
			default:
				t.Error("Serve returned before the injector released the held input")
			}
		})
	}
}

type sasInjector struct {
	*injector
	sas chan struct{}
}

func (s *sasInjector) SendSAS() { s.sas <- struct{}{} }

func TestSendSAS(t *testing.T) {
	t.Run("plain_injector_ignores_SAS", func(t *testing.T) {
		f := newFixture()
		s := f.connect(t, f.serve())
		if err := s.SendSAS(); err != nil {
			t.Fatalf("SendSAS: %v", err)
		}
		if err := s.Text("ok"); err != nil {
			t.Fatalf("Text after SendSAS: %v", err)
		}
		if got := receive(t, f.injector.events); got != "text ok" {
			t.Errorf("got %q, want %q", got, "text ok")
		}
		s.Close()
		if err := f.ended(t); err != nil {
			t.Errorf("Serve: %v", err)
		}
	})

	t.Run("fallback_to_SASInjector", func(t *testing.T) {
		f := newFixture()
		si := &sasInjector{injector: f.injector, sas: make(chan struct{}, 4)}
		f.server = server.New(server.Config{
			Capturer: f.capture, Encoders: f.encoders, Injector: si,
			Display: f.display, Cursor: f.cursor,
		})
		s := f.connect(t, f.serve())
		if err := s.SendSAS(); err != nil {
			t.Fatalf("SendSAS: %v", err)
		}
		receive(t, si.sas)
		s.Close()
		if err := f.ended(t); err != nil {
			t.Errorf("Serve: %v", err)
		}
	})

	t.Run("config_hook_overrides_SASInjector", func(t *testing.T) {
		f := newFixture()
		si := &sasInjector{injector: f.injector, sas: make(chan struct{}, 4)}
		hookCh := make(chan struct{}, 4)
		f.server = server.New(server.Config{
			Capturer: f.capture, Encoders: f.encoders, Injector: si,
			Display: f.display, Cursor: f.cursor,
			SendSAS: func() { hookCh <- struct{}{} },
		})
		s := f.connect(t, f.serve())
		if err := s.SendSAS(); err != nil {
			t.Fatalf("SendSAS: %v", err)
		}
		receive(t, hookCh)
		select {
		case <-si.sas:
			t.Error("SASInjector was called despite Config.SendSAS hook")
		default:
		}
		s.Close()
		if err := f.ended(t); err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
}

type authCapturer struct {
	*capturer
	mu  sync.Mutex
	req server.AuthRequester
	set chan bool
}

func (a *authCapturer) SetAuthRequester(fn server.AuthRequester) {
	a.mu.Lock()
	a.req = fn
	a.mu.Unlock()
	a.set <- (fn != nil)
}

func (a *authCapturer) requester() server.AuthRequester {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.req
}

func TestAuthRequestResponse(t *testing.T) {
	f := newFixture()
	ac := &authCapturer{capturer: f.capture, set: make(chan bool, 4)}
	f.server = server.New(server.Config{
		Capturer: ac, Encoders: f.encoders, Injector: f.injector,
		Display: f.display, Cursor: f.cursor,
	})

	reqs := make(chan client.AuthRequest, 4)
	stream := f.serve()
	s, err := client.Connect(stream, client.Config{
		Decoders:  f.decoders,
		Presenter: f.present,
		OnAuth:    func(req client.AuthRequest) { reqs <- req },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	if got := receive(t, ac.set); !got {
		t.Fatal("expected SetAuthRequester(non-nil) at session start")
	}

	// First request (wrong password) and retry with error message.
	type reply struct {
		u, p string
		err  error
	}
	resCh := make(chan reply, 1)
	go func() {
		u, p, err := ac.requester()(context.Background(), server.AuthRequest{NeedUsername: true, Message: "macOS is locked"})
		resCh <- reply{u, p, err}
	}()

	gotReq := receive(t, reqs)
	if !gotReq.NeedUsername || gotReq.Message != "macOS is locked" {
		t.Fatalf("OnAuth got %+v, want NeedUsername=true Message=%q", gotReq, "macOS is locked")
	}
	if err := s.Authenticate("alice", "pw123"); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	gotReply := receive(t, resCh)
	if gotReply.err != nil || gotReply.u != "alice" || gotReply.p != "pw123" {
		t.Fatalf("requester returned %+v, want (alice, pw123, nil)", gotReply)
	}

	s.Close()
	if err := f.ended(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if got := receive(t, ac.set); got {
		t.Fatal("expected SetAuthRequester(nil) at session end")
	}
}

func TestRoundTrip(t *testing.T) {
	useHeartbeats(t, fast)
	f := newFixture()
	s := f.connect(t, f.serve())
	deadline := time.Now().Add(5 * time.Second)
	for s.RTT() == 0 && time.Now().Before(deadline) {
		time.Sleep(fast.Interval)
	}
	if s.RTT() <= 0 {
		t.Error("no round trip measured")
	}
}

func TestKeyframeAfterDrop(t *testing.T) {
	f := newFixture()
	f.encoders.size = 64 << 10
	f.present.gate = make(chan struct{})
	s := f.connect(t, f.serve())

	// The client holds its first picture, so the stream backs up and the
	// server drops units.
	for n := 1; n <= 40; n++ {
		f.capture.frames <- &frame{n: n, w: 64, h: 40, at: time.Now()}
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(f.capture.frames) > 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if asked, _ := f.encoders.keysAsked(); asked == 0 {
		t.Fatal("the encoder was never asked for a keyframe after the drops")
	}
	close(f.present.gate)
	f.capture.frames <- &frame{n: 99, w: 64, h: 40, at: time.Now()}
	for got := 0; got != 99; {
		got = receive(t, f.present.pictures)
	}
	if n := f.decoders.failures.Load(); n != 0 {
		t.Errorf("the decoder met %d units with a missing reference", n)
	}
	if _, total := f.encoders.keysAsked(); total != 41 {
		t.Errorf("encoded %d frames, want all 41", total)
	}
	s.Close()
}

func TestKeyframeRequest(t *testing.T) {
	f := newFixture()
	f.connect(t, f.serve())
	f.capture.frames <- &frame{n: 1, w: 64, h: 40, at: time.Now()}
	receive(t, f.present.pictures)

	f.decoders.failNext.Store(true)
	f.capture.frames <- &frame{n: 2, w: 64, h: 40, at: time.Now()}
	// The client asks for a keyframe; the server's next frame is one.
	deadline := time.Now().Add(5 * time.Second)
	for asked, _ := f.encoders.keysAsked(); asked < 2 && time.Now().Before(deadline); asked, _ = f.encoders.keysAsked() {
		f.capture.frames <- &frame{n: 3, w: 64, h: 40, at: time.Now()}
		time.Sleep(10 * time.Millisecond)
	}
	if asked, _ := f.encoders.keysAsked(); asked < 2 {
		t.Fatalf("keyframes asked %d times, want again after the client's request", asked)
	}
	f.capture.frames <- &frame{n: 4, w: 64, h: 40, at: time.Now()}
	for got := 0; got != 4; {
		got = receive(t, f.present.pictures)
	}
}

func TestEndByServer(t *testing.T) {
	f := newFixture()
	s := f.connect(t, f.serve())
	f.cancel()
	if err := f.ended(t); err != context.Canceled {
		t.Errorf("Serve: %v, want %v", err, context.Canceled)
	}
	<-s.Done()
	var closed *client.ClosedError
	if !errors.As(s.Err(), &closed) || closed.Reason != "the server stopped" {
		t.Errorf("the client's error: %v, want the server's reason", s.Err())
	}
}

// TestEndByEncoder has the encoder of a running session fail: the server can
// tell it from every other end, and the client reads why.
func TestEndByEncoder(t *testing.T) {
	broken := errors.New("no free encoder session")
	for name, set := range map[string]func(e *encoders){
		"does not open":     func(e *encoders) { e.fail = broken },
		"refuses a picture": func(e *encoders) { e.refuse = broken },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			set(f.encoders)
			s := f.connect(t, f.serve())
			f.capture.frames <- &frame{n: 1, w: 64, h: 40, at: time.Now()}
			if err := f.ended(t); !errors.Is(err, server.ErrEncoder) || !errors.Is(err, broken) {
				t.Errorf("Serve: %v, want %v with %v", err, server.ErrEncoder, broken)
			}
			<-s.Done()
			var closed *client.ClosedError
			if !errors.As(s.Err(), &closed) || !strings.Contains(closed.Reason, broken.Error()) {
				t.Errorf("the client's error: %v, want the encoder's", s.Err())
			}
		})
	}
}

func TestEndByStreamError(t *testing.T) {
	f := newFixture()
	stream := f.serve()
	s := f.connect(t, stream)
	stream.Close()
	if err := f.ended(t); err == nil {
		t.Error("Serve returned nil for a broken stream")
	}
	<-s.Done()
	if s.Err() == nil {
		t.Error("the client's session ended without an error")
	}
}

// failingCapturer fails its first capture and keeps the context it came with,
// which a capturer holding a desktop session waits on to close it.
type failingCapturer struct{ ctx chan context.Context }

func (c failingCapturer) Next(ctx context.Context) (server.Frame, error) {
	c.ctx <- ctx
	return nil, errors.New("the capture broke")
}

func TestEndByFailedCaptureEndsItsContext(t *testing.T) {
	f := newFixture()
	c := failingCapturer{ctx: make(chan context.Context, 1)}
	f.server = server.New(server.Config{Capturer: c, Encoders: f.encoders, Display: f.display})
	f.connect(t, f.serve())
	ctx := receive(t, c.ctx)
	if err := f.ended(t); err == nil || err.Error() != "the capture broke" {
		t.Errorf("served %v, want the capture's error", err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Error("the capture's context outlived its session")
	}
}

func TestEndByMissedHeartbeats(t *testing.T) {
	useHeartbeats(t, fast)
	f := newFixture()
	l := newLink(f.serve())
	s := f.connect(t, l.client)
	time.Sleep(3 * fast.Interval)
	l.cut.Store(true) // the stream stays open but carries nothing
	if err := f.ended(t); err != server.ErrTimeout {
		t.Errorf("Serve: %v, want %v", err, server.ErrTimeout)
	}
	<-s.Done()
	if s.Err() != client.ErrTimeout {
		t.Errorf("the client's error: %v, want %v", s.Err(), client.ErrTimeout)
	}
}

// link relays between a client and a server until cut, then swallows
// everything without closing either end.
type link struct {
	client net.Conn
	cut    atomic.Bool
}

func newLink(server net.Conn) *link {
	a, b := net.Pipe()
	l := &link{client: a}
	go l.pump(server, b)
	go l.pump(b, server)
	return l
}

func (l *link) pump(dst, src net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if err != nil {
			if !l.cut.Load() {
				dst.Close()
			}
			return
		}
		if !l.cut.Load() {
			dst.Write(buf[:n])
		}
	}
}

func TestBusy(t *testing.T) {
	f := newFixture()
	first := f.connect(t, f.serve())
	served := f.served
	f.served = make(chan error, 1)
	_, err := client.Connect(f.serve(), client.Config{Decoders: f.decoders, Presenter: f.present})
	var closed *client.ClosedError
	if !errors.As(err, &closed) || closed.Reason != server.ErrBusy.Error() {
		t.Errorf("Connect to a busy server: %v, want its refusal", err)
	}
	if err := receive(t, f.served); err != server.ErrBusy {
		t.Errorf("the second Serve: %v, want %v", err, server.ErrBusy)
	}
	first.Close()
	if err := receive(t, served); err != nil {
		t.Errorf("the first Serve: %v", err)
	}
}

func TestNoCodec(t *testing.T) {
	f := newFixture()
	f.decoders.codecs = []string{"vp9"}
	_, err := client.Connect(f.serve(), client.Config{Decoders: f.decoders, Width: 1280, Height: 800, Scale: 2})
	if !errors.Is(err, client.ErrNoCodec) {
		t.Errorf("Connect: %v, want %v", err, client.ErrNoCodec)
	}
	if err := f.ended(t); err != server.ErrNoCodec {
		t.Errorf("Serve: %v, want %v", err, server.ErrNoCodec)
	}

	// A client that leaves the choice to the server, as one before HEVC and
	// AV1 did, hears its reason.
	f = newFixture()
	conn, _, err := wire.Open(f.serve(), wire.Hello{Codecs: []string{"vp9"}}, wire.DefaultHeartbeats)
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err = conn.Receive(); err != nil {
			break
		}
	}
	var closed *wire.ClosedError
	if !errors.As(err, &closed) || closed.Reason != server.ErrNoCodec.Error() {
		t.Errorf("the client's error: %v, want the server's reason", err)
	}
	if err := f.ended(t); err != server.ErrNoCodec {
		t.Errorf("Serve: %v, want %v", err, server.ErrNoCodec)
	}
}

// TestSlowReader keeps a client from reading while the server captures
// megabyte units as fast as it can: the server drops them instead of
// keeping them.
func TestSlowReader(t *testing.T) {
	// Heartbeats long enough that the client, which never reads the server's,
	// keeps the session through the test.
	useHeartbeats(t, wire.Heartbeats{Interval: time.Second, Timeout: time.Minute})
	f := newFixture()
	f.capture.frames = make(chan *frame)
	f.capture.idle = make(chan struct{})
	f.encoders.size = 1 << 20
	stream := f.serve()
	// A client that completes the handshake and beats, but never reads.
	conn, _, err := wire.Open(stream, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close("done")

	heap := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	seq := 0
	sendFrames := func(n int) {
		deadline := time.After(10 * time.Second)
		for range n {
			seq++
			select {
			case f.capture.frames <- &frame{n: seq, w: 64, h: 40, at: time.Now()}:
			case <-deadline:
				t.Fatalf("captured %d frames before timing out", seq-1)
			}
		}
		select {
		case <-f.capture.idle:
		case <-deadline:
			t.Fatal("timed out waiting for the stream goroutine to settle")
		}
	}
	sendFrames(50)
	before := heap()
	sendFrames(450)
	after := heap()
	t.Logf("heap %d KiB, then %d KiB", before>>10, after>>10)
	if after > before+8<<20 {
		t.Errorf("the heap grew from %d to %d MiB over 450 MiB of units", before>>20, after>>20)
	}
	f.cancel()
	f.ended(t)
}
