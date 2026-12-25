package server_test

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

type fakeClipboard struct {
	mu      sync.Mutex
	count   int64
	content server.ClipboardContent
	writes  []server.ClipboardContent
}

func (c *fakeClipboard) ChangeCount() (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count, true
}

func (c *fakeClipboard) Read() (server.ClipboardContent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.content, nil
}

func (c *fakeClipboard) Write(v server.ClipboardContent) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes = append(c.writes, v)
	c.content = v
	c.count++
	return nil
}

func (c *fakeClipboard) set(v server.ClipboardContent) {
	c.mu.Lock()
	c.content = v
	c.count++
	c.mu.Unlock()
}

func (c *fakeClipboard) writeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.writes)
}

func serveStream(srv *server.Server, ctx context.Context) (net.Conn, chan error) {
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, b) }()
	return a, done
}

func serveStreamWith(srv *server.Server, ctx context.Context, opts server.SessionOptions) (net.Conn, chan error) {
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- srv.ServeWith(ctx, b, opts) }()
	return a, done
}

// TestServerReadOnlyEnforcement verifies server-enforced read-only mode,
// including nil Injector safety, capability announcements, dropping/refusing
// all writes from a raw peer that ignores CapReadOnly, and orthogonal
// server-to-client file/clipboard delivery.
func TestServerReadOnlyEnforcement(t *testing.T) {
	useHeartbeats(t, fast)

	t.Run("nil_injector_safe", func(t *testing.T) {
		cap := newCapturer()
		enc := &encoders{codecs: []string{"h264"}}
		srv := server.New(server.Config{
			Capturer: cap,
			Encoders: enc,
			ReadOnly: true,
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stream, served := serveStream(srv, ctx)
		pres := newPresenter()
		s, err := client.Connect(stream, client.Config{
			Decoders:  &decoders{codecs: []string{"h264"}},
			Presenter: pres,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !s.ServerReadOnly() || s.CanControl() || !s.ReadOnly() {
			t.Fatalf("client state: ServerReadOnly=%v CanControl=%v ReadOnly=%v", s.ServerReadOnly(), s.CanControl(), s.ReadOnly())
		}
		cap.frames <- &frame{n: 7, w: 64, h: 40, at: time.Now()}
		if got := receive(t, pres.pictures); got != 7 {
			t.Fatalf("presented %d, want 7", got)
		}
		s.Close()
		if err := receive(t, served); err != nil {
			t.Fatalf("Serve: %v", err)
		}
	})

	t.Run("enforced_against_ignoring_peer", func(t *testing.T) {
		cap := newCapturer()
		ac := &authCapturer{capturer: cap, set: make(chan bool, 4)}
		enc := &encoders{codecs: []string{"h264"}}
		inj := &injector{events: make(chan string, 64)}
		ri := releaseInjector{inj}
		di := deltaInjector{inj}
		_ = di
		disp := &display{follows: make(chan string, 16)}
		cb := &fakeClipboard{}
		dropDir := t.TempDir()
		sasCalled := atomic.Bool{}

		srv := server.New(server.Config{
			Capturer:  ac,
			Encoders:  enc,
			Injector:  ri,
			Display:   disp,
			Clipboard: cb,
			SendSAS:   func() { sasCalled.Store(true) },
			Files:     &server.Files{DropDir: func() (string, error) { return dropDir, nil }},
			ReadOnly:  true,
		})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stream, served := serveStream(srv, ctx)

		// Raw wire peer pretending to be an older client that ignores CapReadOnly.
		conn, srvHello, err := wire.Open(stream, wire.Hello{
			Codecs:       []string{"h264"},
			View:         wire.View{Width: 1280, Height: 800, Scale: 2},
			Capabilities: wire.CapClipboard | wire.CapFiles | wire.CapServerFiles,
		}, wire.DefaultHeartbeats)
		if err != nil {
			t.Fatal(err)
		}
		if !srvHello.Capabilities.Has(wire.CapReadOnly) {
			t.Fatalf("server hello missing CapReadOnly: %#x", srvHello.Capabilities)
		}
		if srvHello.Capabilities.Has(wire.CapPointerDelta) || srvHello.Capabilities.Has(wire.CapFiles) {
			t.Fatalf("read-only server announced write caps: %#x", srvHello.Capabilities)
		}
		if !srvHello.Capabilities.Has(wire.CapClipboard) || !srvHello.Capabilities.Has(wire.CapClipboardSendOnly) {
			t.Fatalf("read-only server with Clipboard should announce CapClipboard|CapClipboardSendOnly: %#x", srvHello.Capabilities)
		}

		gotMsgs := make(chan wire.Message, 64)
		go func() {
			for {
				m, err := conn.Receive()
				if err != nil {
					return
				}
				gotMsgs <- m
			}
		}()

		// Send forbidden writes from the ignoring peer.
		_ = conn.Send(&wire.View{Width: 800, Height: 600, Scale: 1})
		_ = conn.Send(&wire.Key{Usage: 4, Down: true})
		_ = conn.Send(&wire.Text{Text: "nope"})
		_ = conn.Send(&wire.Pointer{X: 10, Y: 20, Buttons: wire.ButtonLeft})
		_ = conn.Send(&wire.PointerDelta{DX: 5, DY: -3, Buttons: wire.ButtonLeft})
		_ = conn.Send(&wire.Wheel{DX: 0, DY: 120})
		_ = conn.Send(&wire.SAS{})
		_ = conn.SendBulk(context.Background(), &wire.Clipboard{Text: "from-ro-client"})
		_ = conn.SendBulk(context.Background(), &wire.FileStart{ID: 1, Kind: wire.FileDrop, Total: 4, Count: 1})
		_ = conn.SendBulk(context.Background(), &wire.FileStart{ID: 3, Kind: wire.FileClipboard, Total: 4, Count: 1})

		// Verify file transfers from the read-only client are refused.
		refused := map[uint32]string{}
		deadline := time.After(3 * time.Second)
		for len(refused) < 2 {
			select {
			case m := <-gotMsgs:
				if fr, ok := m.(*wire.FileResult); ok {
					refused[fr.ID] = fr.Error
				}
			case <-deadline:
				t.Fatalf("timed out waiting for FileResult refusals; got %v", refused)
			}
		}
		if refused[1] == "" || refused[3] == "" {
			t.Errorf("expected both drop and clipboard file transfers refused, got %v", refused)
		}

		// Server-to-client file sending remains orthogonal and works!
		if !srv.CanSendFiles() {
			t.Error("CanSendFiles() = false on read-only server with CapServerFiles client, want true")
		}
		srcFile := filepath.Join(t.TempDir(), "hello.txt")
		if err := os.WriteFile(srcFile, []byte("hi"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := srv.SendFiles([]string{srcFile}); err != nil {
			t.Fatalf("SendFiles: %v", err)
		}
		sawStart := false
		deadline = time.After(3 * time.Second)
		for !sawStart {
			select {
			case m := <-gotMsgs:
				if fs, ok := m.(*wire.FileStart); ok && fs.Kind == wire.FileDrop {
					sawStart = true
				}
			case <-deadline:
				t.Fatal("timed out waiting for server-sent FileStart")
			}
		}

		// Server-to-client clipboard remains orthogonal and works!
		cb.set(server.ClipboardContent{Text: "from-server"})
		sawClip := false
		deadline = time.After(3 * time.Second)
		for !sawClip {
			select {
			case m := <-gotMsgs:
				if cm, ok := m.(*wire.Clipboard); ok && cm.Text == "from-server" {
					sawClip = true
				}
			case <-deadline:
				t.Fatal("timed out waiting for server-to-client Clipboard")
			}
		}

		conn.Close("done")
		if err := receive(t, served); err != nil {
			t.Fatalf("Serve: %v", err)
		}

		// Verify zero side effects on server input, display, auth, clipboard write.
		select {
		case ev := <-inj.events:
			t.Errorf("unexpected injector event in read-only mode: %q", ev)
		default:
		}
		if sasCalled.Load() {
			t.Error("SendSAS was called in read-only mode")
		}
		select {
		case f := <-disp.follows:
			t.Errorf("unexpected display Follow in read-only mode: %q", f)
		default:
		}
		if n := disp.restores.Load(); n != 0 {
			t.Errorf("Display.Restore called %d times for read-only session, want 0", n)
		}
		select {
		case v := <-ac.set:
			t.Errorf("SetAuthRequester(%v) called for read-only session", v)
		default:
		}
		if w := cb.writeCount(); w != 0 {
			t.Errorf("Clipboard.Write called %d times from read-only client, want 0", w)
		}
	})
}

// TestMultiSessionLimitsAndController checks MaxSessions (default 1, >1, <0),
// single-controller enforcement, and ServeWith per-session ReadOnly.
func TestMultiSessionLimitsAndController(t *testing.T) {
	useHeartbeats(t, fast)

	t.Run("default_single_session_refuses_readonly", func(t *testing.T) {
		f := newFixture()
		s1 := f.connect(t, f.serve())
		defer s1.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a2, done2 := serveStream(f.server, ctx)
		_, err := client.Connect(a2, client.Config{Decoders: f.decoders, ReadOnly: true})
		var closed *client.ClosedError
		if !errors.As(err, &closed) || closed.Reason != server.ErrBusy.Error() {
			t.Fatalf("second Connect with MaxSessions=0: %v, want ErrBusy", err)
		}
		if err := receive(t, done2); err != server.ErrBusy {
			t.Fatalf("second Serve = %v, want ErrBusy", err)
		}
	})

	t.Run("max_sessions_and_single_controller", func(t *testing.T) {
		cap := newCapturer()
		enc := &encoders{codecs: []string{"h264"}}
		inj := &injector{events: make(chan string, 64)}
		disp := &display{follows: make(chan string, 16)}
		srv := server.New(server.Config{
			Capturer:    cap,
			Encoders:    enc,
			Injector:    inj,
			Display:     disp,
			MaxSessions: 3,
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		// 1st session: interactive controller.
		a1, done1 := serveStream(srv, ctx)
		p1 := newPresenter()
		c1, err := client.Connect(a1, client.Config{
			Decoders: &decoders{codecs: []string{"h264"}}, Presenter: p1,
			Width: 1280, Height: 800, Scale: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := receive(t, disp.follows); got != "1280x800@2" {
			t.Fatalf("controller follow = %q", got)
		}

		// 2nd interactive client is refused with ErrBusy while controller is active.
		aBusy, doneBusy := serveStream(srv, ctx)
		_, err = client.Connect(aBusy, client.Config{Decoders: &decoders{codecs: []string{"h264"}}})
		var closed *client.ClosedError
		if !errors.As(err, &closed) || closed.Reason != server.ErrBusy.Error() {
			t.Fatalf("2nd interactive client = %v, want ErrBusy", err)
		}
		if err := receive(t, doneBusy); err != server.ErrBusy {
			t.Fatalf("2nd interactive Serve = %v, want ErrBusy", err)
		}

		// 2nd session: read-only viewer joins alongside controller.
		ready2 := make(chan struct{})
		a2, done2 := serveStreamWith(srv, ctx, server.SessionOptions{OnStart: func(bool) { close(ready2) }})
		p2 := newPresenter()
		c2, err := client.Connect(a2, client.Config{
			Decoders: &decoders{codecs: []string{"h264"}}, Presenter: p2, ReadOnly: true,
		})
		if err != nil {
			t.Fatalf("read-only viewer 2: %v", err)
		}
		defer c2.Close()
		receive(t, ready2)

		// 3rd session: interactive client forced read-only via ServeWith joins!
		ready3 := make(chan struct{})
		a3, done3 := serveStreamWith(srv, ctx, server.SessionOptions{ReadOnly: true, OnStart: func(bool) { close(ready3) }})
		p3 := newPresenter()
		c3, err := client.Connect(a3, client.Config{
			Decoders: &decoders{codecs: []string{"h264"}}, Presenter: p3,
		})
		if err != nil {
			t.Fatalf("ServeWith read-only viewer 3: %v", err)
		}
		defer c3.Close()
		receive(t, ready3)
		if !c3.ServerReadOnly() || c3.CanControl() {
			t.Fatalf("c3 expected ServerReadOnly=true CanControl=false")
		}

		// 4th session (even read-only) is refused because MaxSessions == 3.
		a4, done4 := serveStream(srv, ctx)
		_, err = client.Connect(a4, client.Config{Decoders: &decoders{codecs: []string{"h264"}}, ReadOnly: true})
		if !errors.As(err, &closed) || closed.Reason != server.ErrBusy.Error() {
			t.Fatalf("4th client over MaxSessions=3: %v, want ErrBusy", err)
		}
		if err := receive(t, done4); err != server.ErrBusy {
			t.Fatalf("4th Serve = %v, want ErrBusy", err)
		}

		// Single shared encoder opened for all 3 h264 sessions; all 3 receive frames.
		cap.frames <- &frame{n: 11, w: 64, h: 40, at: time.Now()}
		for i, p := range []*presenter{p1, p2, p3} {
			if got := receive(t, p.pictures); got != 11 {
				t.Errorf("client %d got frame %d, want 11", i+1, got)
			}
		}
		enc.mu.Lock()
		opened := len(enc.opened)
		enc.mu.Unlock()
		if opened != 1 {
			t.Errorf("opened %d encoders for 3 h264 clients, want 1", opened)
		}

		// Read-only viewer c2 disconnecting does NOT restore display while controller c1 is active.
		c2.Close()
		if err := receive(t, done2); err != nil {
			t.Fatalf("c2 Serve: %v", err)
		}
		if n := disp.restores.Load(); n != 0 {
			t.Errorf("Display.Restore called %d times when read-only viewer left, want 0", n)
		}

		// Controller c1 disconnects -> display restores ONCE, and a new controller c4 can join alongside c3!
		c1.Close()
		if err := receive(t, done1); err != nil {
			t.Fatalf("c1 Serve: %v", err)
		}
		if n := disp.restores.Load(); n != 1 {
			t.Errorf("Display.Restore called %d times after controller left, want 1", n)
		}

		aNewCtrl, doneNewCtrl := serveStream(srv, ctx)
		cNewCtrl, err := client.Connect(aNewCtrl, client.Config{
			Decoders: &decoders{codecs: []string{"h264"}}, Presenter: newPresenter(),
			Width: 1600, Height: 900, Scale: 1,
		})
		if err != nil {
			t.Fatalf("new controller after old left: %v", err)
		}
		if got := receive(t, disp.follows); got != "1600x900@1" {
			t.Fatalf("new controller follow = %q", got)
		}
		cNewCtrl.Close()
		c3.Close()
		receive(t, doneNewCtrl)
		receive(t, done3)
	})

	t.Run("unlimited_sessions", func(t *testing.T) {
		cap := newCapturer()
		enc := &encoders{codecs: []string{"h264"}}
		srv := server.New(server.Config{
			Capturer:    cap,
			Encoders:    enc,
			Display:     &display{follows: make(chan string, 16)},
			ReadOnly:    true,
			MaxSessions: -1,
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var clients []*client.Session
		var presenters []*presenter
		var dones []chan error
		var readies []chan struct{}
		for range 5 {
			ready := make(chan struct{})
			a, done := serveStreamWith(srv, ctx, server.SessionOptions{
				ReadOnly: true,
				OnStart:  func(bool) { close(ready) },
			})
			p := newPresenter()
			c, err := client.Connect(a, client.Config{Decoders: &decoders{codecs: []string{"h264"}}, Presenter: p})
			if err != nil {
				t.Fatal(err)
			}
			clients = append(clients, c)
			presenters = append(presenters, p)
			dones = append(dones, done)
			readies = append(readies, ready)
		}
		for _, r := range readies {
			receive(t, r)
		}
		cap.frames <- &frame{n: 42, w: 64, h: 40, at: time.Now()}
		for i, p := range presenters {
			if got := receive(t, p.pictures); got != 42 {
				t.Errorf("viewer %d got %d, want 42", i, got)
			}
		}
		for i, c := range clients {
			c.Close()
			if err := receive(t, dones[i]); err != nil {
				t.Errorf("viewer %d Serve: %v", i, err)
			}
		}
	})
}

// refCheckEncoders mimics internal/encode: it asserts that each *capture.Frame
// has not been released while Encode reads it, and calls cf.Done() on return.
type refCheckEncoders struct {
	mu       sync.Mutex
	released map[*capture.Frame]*atomic.Bool
	seq      map[string]uint32
	uaf      atomic.Int32
}

func (e *refCheckEncoders) Codecs() []string { return []string{"hevc", "h264"} }

func (e *refCheckEncoders) New(name string, w, h int) (server.Encoder, error) {
	return &refCheckEncoder{e: e, codec: name, first: true}, nil
}

func (e *refCheckEncoders) units(codec string) uint32 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seq[codec]
}

type refCheckEncoder struct {
	e     *refCheckEncoders
	codec string
	first bool
}

func (c *refCheckEncoder) Encode(f server.Frame, key bool) ([]byte, bool, error) {
	cf := f.(*capture.Frame)
	defer cf.Done()

	c.e.mu.Lock()
	rel := c.e.released[cf]
	c.e.mu.Unlock()
	if rel.Load() {
		c.e.uaf.Add(1)
	}
	key = key || c.first
	c.first = false
	c.e.mu.Lock()
	c.e.seq[c.codec]++
	seq := c.e.seq[c.codec]
	c.e.mu.Unlock()
	unit := make([]byte, 13)
	binary.BigEndian.PutUint32(unit, seq)
	binary.BigEndian.PutUint32(unit[4:], seq-1)
	if key {
		unit[8] = 1
	}
	binary.BigEndian.PutUint32(unit[9:], uint32(cf.Data[0]))
	return unit, key, nil
}

func (c *refCheckEncoder) Close() error { return nil }

type captureFrameSource struct {
	frames chan *capture.Frame
}

func (c *captureFrameSource) Next(ctx context.Context) (server.Frame, error) {
	select {
	case f := <-c.frames:
		return f, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestMultiCodecFrameRefCounting verifies that when concurrent clients negotiate
// different codecs (hevc + h264), capture.Frame backing buffers are reference
// counted with Retain/Done, never released while another encoder still reads them,
// and released once the next frame came.
func TestMultiCodecFrameRefCounting(t *testing.T) {
	useHeartbeats(t, fast)
	src := &captureFrameSource{frames: make(chan *capture.Frame, 8)}
	enc := &refCheckEncoders{
		released: map[*capture.Frame]*atomic.Bool{},
		seq:      map[string]uint32{},
	}
	srv := server.New(server.Config{
		Capturer:    src,
		Encoders:    enc,
		ReadOnly:    true,
		MaxSessions: 4,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ready1 := make(chan struct{})
	a1, done1 := serveStreamWith(srv, ctx, server.SessionOptions{
		ReadOnly: true,
		OnStart:  func(bool) { close(ready1) },
	})
	p1 := newPresenter()
	c1, err := client.Connect(a1, client.Config{Decoders: &decoders{codecs: []string{"hevc"}}, Presenter: p1})
	if err != nil {
		t.Fatal(err)
	}
	ready2 := make(chan struct{})
	a2, done2 := serveStreamWith(srv, ctx, server.SessionOptions{
		ReadOnly: true,
		OnStart:  func(bool) { close(ready2) },
	})
	p2 := newPresenter()
	c2, err := client.Connect(a2, client.Config{Decoders: &decoders{codecs: []string{"h264"}}, Presenter: p2})
	if err != nil {
		t.Fatal(err)
	}
	receive(t, ready1)
	receive(t, ready2)
	if c1.Codec() != "hevc" || c2.Codec() != "h264" {
		t.Fatalf("codecs = %q, %q; want hevc, h264", c1.Codec(), c2.Codec())
	}

	var releaseCount atomic.Int32
	var previous *atomic.Bool
	for n := 1; n <= 5; n++ {
		relFlag := &atomic.Bool{}
		cf := capture.NewFrame(codec.Frame{
			Format: codec.BGRA, Width: 16, Height: 16, Data: []byte{byte(n)},
		}, time.Now(), func() {
			relFlag.Store(true)
			releaseCount.Add(1)
		})
		enc.mu.Lock()
		enc.released[cf] = relFlag
		enc.mu.Unlock()
		src.frames <- cf
		if got := receive(t, p1.pictures); got != n {
			t.Fatalf("hevc client got %d, want %d", got, n)
		}
		if got := receive(t, p2.pictures); got != n {
			t.Fatalf("h264 client got %d, want %d", got, n)
		}
		if relFlag.Load() {
			t.Fatalf("frame %d was released while a session may ask for it again", n)
		}
		if previous != nil && !previous.Load() {
			t.Fatalf("frame %d was not released once the next came", n-1)
		}
		previous = relFlag
	}
	if enc.uaf.Load() != 0 {
		t.Fatalf("detected %d use-after-release reads across codecs", enc.uaf.Load())
	}
	c1.Close()
	c2.Close()
	receive(t, done1)
	receive(t, done2)
	if got := releaseCount.Load(); got != 5 {
		t.Errorf("releaseCount = %d, want 5", got)
	}
}

// stillSource returns one frame and then none, as a capturer does while the
// screen is still.
type stillSource struct {
	captureFrameSource
	gone atomic.Bool
}

func (c *stillSource) Still() bool { return !c.gone.Load() }

// stillServer serves a still screen that shows n to viewers of any codec.
func stillServer(t *testing.T, n byte) (*server.Server, *stillSource, *refCheckEncoders) {
	useHeartbeats(t, wire.Heartbeats{Interval: 50 * time.Millisecond, Timeout: 5 * time.Second})
	src := &stillSource{captureFrameSource: captureFrameSource{frames: make(chan *capture.Frame, 1)}}
	enc := &refCheckEncoders{released: map[*capture.Frame]*atomic.Bool{}, seq: map[string]uint32{}}
	src.show(enc, n)
	return server.New(server.Config{Capturer: src, Encoders: enc, ReadOnly: true, MaxSessions: 4}), src, enc
}

func (c *stillSource) show(enc *refCheckEncoders, n byte) {
	released := &atomic.Bool{}
	f := capture.NewFrame(codec.Frame{Format: codec.BGRA, Width: 16, Height: 16, Data: []byte{n}},
		time.Now().Add(-time.Minute), func() { released.Store(true) })
	enc.mu.Lock()
	enc.released[f] = released
	enc.mu.Unlock()
	c.frames <- f
}

func joinStill(t *testing.T, srv *server.Server, d *decoders) (*client.Session, *presenter) {
	t.Helper()
	a, served := serveStream(srv, context.Background())
	p := newPresenter()
	c, err := client.Connect(a, client.Config{Decoders: d, Presenter: p})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Close()
		receive(t, served)
	})
	return c, p
}

// TestStillScreen checks that a session that joins, asks for a keyframe or
// missed the last picture gets it while the capturer returns no other.
func TestStillScreen(t *testing.T) {
	for _, name := range []string{"h264", "hevc"} {
		t.Run("joining in "+name, func(t *testing.T) {
			srv, src, enc := stillServer(t, 7)
			_, p1 := joinStill(t, srv, &decoders{codecs: []string{"h264"}})
			if got := receive(t, p1.pictures); got != 7 {
				t.Fatalf("the first viewer got %d", got)
			}
			second := &decoders{codecs: []string{name}}
			_, p2 := joinStill(t, srv, second)
			if got := receive(t, p2.pictures); got != 7 {
				t.Fatalf("the second viewer got %d", got)
			}
			if n := second.failures.Load(); n != 0 {
				t.Errorf("the second viewer failed to decode %d units", n)
			}
			// The next change reaches both.
			src.show(enc, 8)
			for _, p := range []*presenter{p1, p2} {
				for got := 7; got != 8; {
					got = receive(t, p.pictures)
				}
			}
			if n := enc.uaf.Load(); n != 0 {
				t.Errorf("read %d released frames", n)
			}
		})
	}

	t.Run("keyframe request", func(t *testing.T) {
		srv, _, enc := stillServer(t, 7)
		d := &decoders{codecs: []string{"h264"}}
		_, p1 := joinStill(t, srv, d)
		receive(t, p1.pictures)
		// The unit the second viewer's joining sends fails to decode, so
		// the first asks for a keyframe.
		d.failNext.Store(true)
		joinStill(t, srv, &decoders{codecs: []string{"h264"}})
		if got := receive(t, p1.pictures); got != 7 {
			t.Errorf("got %d", got)
		}
		if n := d.failures.Load(); n != 1 {
			t.Errorf("failed to decode %d units, want 1", n)
		}
		// Once answered, the still screen is encoded no more.
		time.Sleep(100 * time.Millisecond)
		if n := enc.units("h264"); n != 3 {
			t.Errorf("encoded %d units, want 3", n)
		}
	})

	t.Run("a picture dropped on a slow link", func(t *testing.T) {
		srv, src, enc := stillServer(t, 1)
		a, served := serveStream(srv, context.Background())
		p := newPresenter()
		p.gate = make(chan struct{})
		c, err := client.Connect(a, client.Config{Decoders: &decoders{codecs: []string{"h264"}}, Presenter: p})
		if err != nil {
			t.Fatal(err)
		}
		for n := uint32(1); n < 10; n++ {
			for enc.units("h264") < n {
				time.Sleep(time.Millisecond)
			}
			src.show(enc, byte(n+1))
		}
		close(p.gate)
		for got := 0; got != 10; {
			got = receive(t, p.pictures)
		}
		c.Close()
		receive(t, served)
	})

	t.Run("a picture no longer shown", func(t *testing.T) {
		srv, src, enc := stillServer(t, 7)
		_, p1 := joinStill(t, srv, &decoders{codecs: []string{"h264"}})
		receive(t, p1.pictures)
		src.gone.Store(true)
		_, p2 := joinStill(t, srv, &decoders{codecs: []string{"h264"}})
		select {
		case got := <-p2.pictures:
			t.Errorf("got %d, which the screen no longer shows", got)
		case <-time.After(100 * time.Millisecond):
		}
		src.show(enc, 8)
		if got := receive(t, p2.pictures); got != 8 {
			t.Errorf("got %d", got)
		}
	})
}

// TestMultiSessionSlowViewerDoesNotBlockFastViewer verifies that a stalled
// viewer never blocks capture or fast viewers, and recovers on a keyframe
// once it resumes reading.
func TestMultiSessionSlowViewerDoesNotBlockFastViewer(t *testing.T) {
	useHeartbeats(t, wire.Heartbeats{Interval: 50 * time.Millisecond, Timeout: 5 * time.Second})
	cap := newCapturer()
	enc := &encoders{codecs: []string{"h264"}, size: 64 << 10}
	srv := server.New(server.Config{
		Capturer:    cap,
		Encoders:    enc,
		ReadOnly:    true,
		MaxSessions: 4,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pFast := newPresenter()
	pSlow := newPresenter()
	pSlow.gate = make(chan struct{})
	dFast := &decoders{codecs: []string{"h264"}}
	dSlow := &decoders{codecs: []string{"h264"}}

	a1, done1 := serveStream(srv, ctx)
	cFast, err := client.Connect(a1, client.Config{Decoders: dFast, Presenter: pFast})
	if err != nil {
		t.Fatal(err)
	}
	a2, done2 := serveStream(srv, ctx)
	cSlow, err := client.Connect(a2, client.Config{Decoders: dSlow, Presenter: pSlow})
	if err != nil {
		t.Fatal(err)
	}

	// Send 30 frames while slow viewer is blocked on frame 1.
	for n := 1; n <= 30; n++ {
		cap.frames <- &frame{n: n, w: 64, h: 40, at: time.Now()}
		if got := receive(t, pFast.pictures); got != n {
			t.Fatalf("fast viewer got %d, want %d", got, n)
		}
	}

	// Unblock slow viewer and feed frames until it receives a post-unblock frame,
	// verifying fast viewer keeps receiving every frame and slow viewer recovers
	// cleanly with zero decoder reference failures.
	close(pSlow.gate)
	receive(t, pSlow.pictures)
	recovered := false
	deadline := time.Now().Add(5 * time.Second)
	for n := 99; !recovered && time.Now().Before(deadline); n++ {
		cap.frames <- &frame{n: n, w: 64, h: 40, at: time.Now()}
		if got := receive(t, pFast.pictures); got != n {
			t.Fatalf("fast viewer got %d, want %d", got, n)
		}
		for draining := true; draining; {
			select {
			case got := <-pSlow.pictures:
				if got >= 99 {
					recovered = true
					draining = false
				}
			default:
				draining = false
			}
		}
		if !recovered {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if !recovered {
		t.Fatal("slow viewer did not recover after unblocking")
	}
	if dSlow.failures.Load() != 0 {
		t.Errorf("slow decoder had %d reference failures, want 0", dSlow.failures.Load())
	}
	cFast.Close()
	cSlow.Close()
	receive(t, done1)
	receive(t, done2)
}

// TestMultiSessionLateJoinerCursorAndAudio checks late-joining keyframe,
// immediate cached cursor state, and shared audio capture fan-out.
func TestMultiSessionLateJoinerCursorAndAudio(t *testing.T) {
	useHeartbeats(t, fast)
	cap := newCapturer()
	enc := &encoders{codecs: []string{"h264"}}
	cur := &cursor{states: make(chan server.CursorState, 16)}
	audSrc := newAudioSource()
	audCodec := &fakeAudio{}
	srv := server.New(server.Config{
		Capturer:     cap,
		Encoders:     enc,
		Cursor:       cur,
		Audio:        audSrc,
		AudioEncoder: func() (server.AudioEncoder, error) { return audCodec, nil },
		ReadOnly:     true,
		MaxSessions:  4,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Viewer 1 joins with NoAudio -> AudioSource must NOT open.
	a1, done1 := serveStream(srv, ctx)
	p1 := newPresenter()
	c1, err := client.Connect(a1, client.Config{
		Decoders: &decoders{codecs: []string{"h264"}}, Presenter: p1, NoAudio: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cap.frames <- &frame{n: 1, w: 64, h: 40, at: time.Now()}
	if got := receive(t, p1.pictures); got != 1 {
		t.Fatalf("c1 got %d, want 1", got)
	}
	if audSrc.opens.Load() != 0 {
		t.Fatalf("audio opened %d times with only NoAudio viewer", audSrc.opens.Load())
	}

	// Emit a cursor shape + position while only viewer 1 is connected.
	cur.states <- server.CursorState{
		Shape:   &server.CursorShape{Width: 2, Height: 2, HotX: 1, HotY: 0, Pixels: make([]byte, 16)},
		X:       12,
		Y:       34,
		Visible: true,
	}
	if got := receive(t, p1.cursor); got != "shape 2x2 at 1,0 of 16 bytes" {
		t.Fatalf("c1 cursor shape = %q", got)
	}
	if got := receive(t, p1.cursor); got != "at 12,34 visible true" {
		t.Fatalf("c1 cursor pos = %q", got)
	}

	// Viewer 2 and Viewer 3 join late WITH audio enabled.
	ready2 := make(chan struct{})
	a2, done2 := serveStreamWith(srv, ctx, server.SessionOptions{ReadOnly: true, OnStart: func(bool) { close(ready2) }})
	p2 := newPresenter()
	c2, err := client.Connect(a2, client.Config{
		Decoders:     &decoders{codecs: []string{"h264"}},
		Presenter:    p2,
		AudioDecoder: func() (client.AudioDecoder, error) { return &fakeAudio{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ready3 := make(chan struct{})
	a3, done3 := serveStreamWith(srv, ctx, server.SessionOptions{ReadOnly: true, OnStart: func(bool) { close(ready3) }})
	p3 := newPresenter()
	c3, err := client.Connect(a3, client.Config{
		Decoders:     &decoders{codecs: []string{"h264"}},
		Presenter:    p3,
		AudioDecoder: func() (client.AudioDecoder, error) { return &fakeAudio{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	receive(t, ready2)
	receive(t, ready3)

	// Late joiners immediately receive cached cursor shape + position without another cursor event!
	for i, p := range []*presenter{p2, p3} {
		if got := receive(t, p.cursor); got != "shape 2x2 at 1,0 of 16 bytes" {
			t.Fatalf("late viewer %d cached shape = %q", i+2, got)
		}
		if got := receive(t, p.cursor); got != "at 12,34 visible true" {
			t.Fatalf("late viewer %d cached pos = %q", i+2, got)
		}
	}

	// Next frame is encoded as a keyframe so late joiners decode immediately with zero failures.
	cap.frames <- &frame{n: 2, w: 64, h: 40, at: time.Now()}
	for i, p := range []*presenter{p1, p2, p3} {
		if got := receive(t, p.pictures); got != 2 {
			t.Fatalf("viewer %d got frame %d, want 2", i+1, got)
		}
	}

	// Single audio capture fans out to BOTH c2 and c3!
	audSrc.play(0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5)
	listen(t, c2, heardLevel(0.5))
	listen(t, c3, heardLevel(0.5))
	if opens := audSrc.opens.Load(); opens != 1 {
		t.Errorf("audio opened %d times for 2 audio viewers, want 1", opens)
	}

	c1.Close()
	c2.Close()
	c3.Close()
	receive(t, done1)
	receive(t, done2)
	receive(t, done3)
}

// TestMultiSessionDisplaysAndServerSelectDisplay verifies Server.SelectDisplay
// broadcasting, single-read-only client SelectDisplay permission, and preventing
// display hijacking when multiple read-only sessions are active.
func TestMultiSessionDisplaysAndServerSelectDisplay(t *testing.T) {
	useHeartbeats(t, fast)
	t.Cleanup(server.SetDisplayPoll(20 * time.Millisecond))

	cap := newCapturer()
	enc := &encoders{codecs: []string{"h264"}}
	d := newDesk()
	srv := server.New(server.Config{
		Capturer:    cap,
		Encoders:    enc,
		Injector:    &injector{events: make(chan string, 16)},
		Display:     d,
		Displays:    d,
		MaxSessions: 4,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1) Single read-only session MAY switch displays (without Follow).
	a1, done1 := serveStream(srv, ctx)
	l1 := make(chan client.DisplayList, 16)
	c1, err := client.Connect(a1, client.Config{
		Decoders:   &decoders{codecs: []string{"h264"}},
		ReadOnly:   true,
		OnDisplays: func(l client.DisplayList) { l1 <- l },
	})
	if err != nil {
		t.Fatal(err)
	}
	if l := receive(t, l1); l.Shown != "a" {
		t.Fatalf("c1 initial shown = %q, want a", l.Shown)
	}
	c1.SelectDisplay("b")
	if l := receive(t, l1); l.Shown != "b" {
		t.Fatalf("single read-only SelectDisplay(b) -> %q, want b", l.Shown)
	}
	noFollow(t, d)

	// 2) Second read-only session joins: now multiple read-only sessions without a controller.
	// Neither read-only viewer can hijack the display; SelectDisplay replies with current "b".
	a2, done2 := serveStream(srv, ctx)
	l2 := make(chan client.DisplayList, 16)
	c2, err := client.Connect(a2, client.Config{
		Decoders:   &decoders{codecs: []string{"h264"}},
		ReadOnly:   true,
		OnDisplays: func(l client.DisplayList) { l2 <- l },
	})
	if err != nil {
		t.Fatal(err)
	}
	if l := receive(t, l2); l.Shown != "b" {
		t.Fatalf("c2 initial shown = %q, want b", l.Shown)
	}
	c2.SelectDisplay("a")
	if l := receive(t, l2); l.Shown != "b" {
		t.Fatalf("hijack attempt by read-only viewer changed shown to %q, want b", l.Shown)
	}

	// 3) Server.SelectDisplay switches display and broadcasts to ALL sessions, forcing a keyframe.
	if err := srv.SelectDisplay("a"); err != nil {
		t.Fatalf("Server.SelectDisplay(a): %v", err)
	}
	if l := receive(t, l1); l.Shown != "a" {
		t.Fatalf("c1 after Server.SelectDisplay(a) = %q, want a", l.Shown)
	}
	if l := receive(t, l2); l.Shown != "a" {
		t.Fatalf("c2 after Server.SelectDisplay(a) = %q, want a", l.Shown)
	}

	// 4) Controlling session joins and switches display -> broadcasts to all sessions AND follows!
	aCtrl, doneCtrl := serveStream(srv, ctx)
	lCtrl := make(chan client.DisplayList, 16)
	cCtrl, err := client.Connect(aCtrl, client.Config{
		Decoders:   &decoders{codecs: []string{"h264"}},
		Width:      1280,
		Height:     800,
		Scale:      2,
		OnDisplays: func(l client.DisplayList) { lCtrl <- l },
	})
	if err != nil {
		t.Fatal(err)
	}
	receive(t, lCtrl)
	if got := receive(t, d.follows); got != "a 1280x800@2" {
		t.Fatalf("controller follow = %q", got)
	}

	cCtrl.SelectDisplay("b")
	if got := receive(t, d.follows); got != "b 1280x800@2" {
		t.Fatalf("controller follow after SelectDisplay(b) = %q", got)
	}
	for name, ch := range map[string]chan client.DisplayList{"c1": l1, "c2": l2, "ctrl": lCtrl} {
		if l := receive(t, ch); l.Shown != "b" {
			t.Errorf("%s shown = %q after controller SelectDisplay(b), want b", name, l.Shown)
		}
	}

	// Read-only viewer c1 cannot hijack while controller is active.
	c1.SelectDisplay("a")
	if l := receive(t, l1); l.Shown != "b" {
		t.Errorf("read-only viewer hijacked display from controller: shown=%q", l.Shown)
	}

	cCtrl.Close()
	c1.Close()
	c2.Close()
	receive(t, doneCtrl)
	receive(t, done1)
	receive(t, done2)
}
