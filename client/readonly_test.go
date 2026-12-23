package client

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

func connectPipeInspect(t *testing.T, dec Decoders, cfg Config, srvCaps wire.Capabilities) (*Session, *wirePeer, *wire.Hello) {
	t.Helper()
	a, b := net.Pipe()
	type res struct {
		conn  *wire.Conn
		hello *wire.Hello
		err   error
	}
	peerCh := make(chan res, 1)
	go func() {
		conn, h, err := wire.Open(b, wire.Hello{Codecs: []string{"h264"}, Capabilities: srvCaps}, wire.DefaultHeartbeats)
		peerCh <- res{conn, h, err}
	}()
	cfg.Decoders = dec
	s, err := Connect(a, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var r res
	select {
	case r = <-peerCh:
	case <-time.After(5 * time.Second):
		t.Fatal("handshake timed out")
	}
	if r.err != nil {
		t.Fatal(r.err)
	}
	peer := &wirePeer{conn: r.conn, received: make(chan wire.Message, 64)}
	go func() {
		for {
			m, err := r.conn.Receive()
			if err != nil {
				return
			}
			peer.received <- m
		}
	}()
	t.Cleanup(func() {
		s.Close()
		r.conn.Close("test done")
	})
	return s, peer, r.hello
}

func assertAllWritesUnsupported(t *testing.T, s *Session, peer *wirePeer) {
	t.Helper()
	if s.CanSendFiles() {
		t.Error("CanSendFiles() = true while read-only, want false")
	}
	if s.CanPointerDelta() {
		t.Error("CanPointerDelta() = true while read-only, want false")
	}
	checks := []struct {
		name string
		err  error
	}{
		{"Key", s.Key(0x04, true)},
		{"Text", s.Text("hi")},
		{"Pointer", s.Pointer(10, 20, ButtonLeft)},
		{"PointerDelta", s.PointerDelta(1, 2, 0)},
		{"Wheel", s.Wheel(0, 120)},
		{"SendSAS", s.SendSAS()},
		{"Authenticate", s.Authenticate("u", "p")},
		{"Resize", s.Resize(800, 600, 1)},
	}
	for _, c := range checks {
		if !errors.Is(c.err, errors.ErrUnsupported) {
			t.Errorf("%s() = %v, want errors.ErrUnsupported", c.name, c.err)
		}
	}
	if _, err := s.SendFiles([]string{"/tmp/a"}); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("SendFiles() = %v, want errors.ErrUnsupported", err)
	}
	expectNoInput(t, peer.received, 40*time.Millisecond)
}

func TestSessionReadOnlyAPI(t *testing.T) {
	t.Run("local_toggle_on_controllable_session", func(t *testing.T) {
		dec := &fakeDecoders{codecs: []string{"h264"}}
		s, peer, _ := connectPipeInspect(t, dec, Config{Width: 400, Height: 200, Scale: 1},
			wire.CapPointerDelta|wire.CapFiles|wire.CapClipboard)

		if s.ServerReadOnly() || !s.CanControl() || s.ReadOnly() {
			t.Fatalf("initial: ServerReadOnly=%v CanControl=%v ReadOnly=%v", s.ServerReadOnly(), s.CanControl(), s.ReadOnly())
		}
		if !s.CanPointerDelta() || !s.CanSendFiles() || !s.SendsClipboard() {
			t.Fatalf("expected interactive caps true: delta=%v files=%v clip=%v", s.CanPointerDelta(), s.CanSendFiles(), s.SendsClipboard())
		}

		if err := s.SetReadOnly(true); err != nil {
			t.Fatalf("SetReadOnly(true): %v", err)
		}
		if !s.ReadOnly() || !s.CanControl() || s.SendsClipboard() {
			t.Fatalf("after SetReadOnly(true): ReadOnly=%v CanControl=%v SendsClipboard=%v", s.ReadOnly(), s.CanControl(), s.SendsClipboard())
		}
		assertAllWritesUnsupported(t, s, peer)

		if err := s.SetReadOnly(false); err != nil {
			t.Fatalf("SetReadOnly(false): %v", err)
		}
		if s.ReadOnly() || !s.CanPointerDelta() || !s.CanSendFiles() || !s.SendsClipboard() {
			t.Fatalf("after SetReadOnly(false): ReadOnly=%v delta=%v files=%v clip=%v", s.ReadOnly(), s.CanPointerDelta(), s.CanSendFiles(), s.SendsClipboard())
		}
		if err := s.Key(0x04, true); err != nil {
			t.Fatalf("Key after restoring control: %v", err)
		}
		expectKey(t, peer.received, 0x04, true)
	})

	t.Run("server_enforced_readonly", func(t *testing.T) {
		dec := &fakeDecoders{codecs: []string{"h264"}}
		s, peer, _ := connectPipeInspect(t, dec, Config{Width: 400, Height: 200, Scale: 1},
			wire.CapReadOnly|wire.CapClipboard|wire.CapClipboardSendOnly)

		if !s.ServerReadOnly() || s.CanControl() || !s.ReadOnly() {
			t.Fatalf("server RO: ServerReadOnly=%v CanControl=%v ReadOnly=%v", s.ServerReadOnly(), s.CanControl(), s.ReadOnly())
		}
		if err := s.SetReadOnly(false); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("SetReadOnly(false) on server RO = %v, want ErrUnsupported", err)
		}
		if s.SendsClipboard() || !s.SyncsClipboard() {
			t.Errorf("clipboard on server RO: sends=%v syncs=%v, want false, true", s.SendsClipboard(), s.SyncsClipboard())
		}
		assertAllWritesUnsupported(t, s, peer)
	})

	t.Run("client_config_readonly_handshake", func(t *testing.T) {
		dec := &fakeDecoders{codecs: []string{"h264"}}
		s, peer, cliHello := connectPipeInspect(t, dec, Config{
			Width:     1920,
			Height:    1080,
			Scale:     2,
			ReadOnly:  true,
			Clipboard: ClipboardBoth,
		}, wire.CapPointerDelta|wire.CapFiles|wire.CapClipboard)

		if !cliHello.Capabilities.Has(wire.CapReadOnly) {
			t.Errorf("client hello missing CapReadOnly: %#x", cliHello.Capabilities)
		}
		if cliHello.Capabilities.Has(wire.CapFiles) {
			t.Errorf("read-only client hello should omit CapFiles: %#x", cliHello.Capabilities)
		}
		if cliHello.View != (wire.View{}) {
			t.Errorf("read-only client hello View = %+v, want zero View", cliHello.View)
		}
		if !cliHello.Capabilities.Has(wire.CapClipboard) || cliHello.Capabilities.Has(wire.CapClipboardSendOnly) {
			t.Errorf("read-only client with ClipboardBoth should announce CapClipboard without SendOnly: %#x", cliHello.Capabilities)
		}
		if !cliHello.Capabilities.Has(wire.CapServerFiles) {
			t.Errorf("read-only client should keep CapServerFiles orthogonal: %#x", cliHello.Capabilities)
		}
		if s.ServerReadOnly() || s.CanControl() || !s.ReadOnly() {
			t.Fatalf("client RO: ServerReadOnly=%v CanControl=%v ReadOnly=%v", s.ServerReadOnly(), s.CanControl(), s.ReadOnly())
		}
		if s.SendsClipboard() || !s.SyncsClipboard() {
			t.Errorf("clipboard on client RO: sends=%v syncs=%v, want false, true", s.SendsClipboard(), s.SyncsClipboard())
		}
		if err := s.SetReadOnly(false); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("SetReadOnly(false) on client RO = %v, want ErrUnsupported", err)
		}
		assertAllWritesUnsupported(t, s, peer)

		// ClipboardClientToServer becomes ClipboardOff in read-only mode.
		s2, _, cliHello2 := connectPipeInspect(t, dec, Config{
			ReadOnly:  true,
			Clipboard: ClipboardClientToServer,
		}, wire.CapClipboard)
		if cliHello2.Capabilities.Has(wire.CapClipboard) {
			t.Errorf("read-only client with ClipboardClientToServer should omit CapClipboard: %#x", cliHello2.Capabilities)
		}
		if s2.SyncsClipboard() {
			t.Error("SyncsClipboard() = true for read-only ClipboardClientToServer, want false")
		}
	})
}

func TestViewReadOnlySuppressesInputAndKeepsZoom(t *testing.T) {
	t.Run("server_readonly_desktop", func(t *testing.T) {
		dec := &fakeDecoders{codecs: []string{"h264"}}
		s, peer, _ := connectPipeInspect(t, dec, Config{Width: 400, Height: 200, Scale: 1},
			wire.CapReadOnly|wire.CapPointerDelta|wire.CapFiles)

		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			return View{
				Session: s,
				TestID:  "remote",
				Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
			}
		}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{
			OS: core.OSMacOS, Idiom: core.IdiomDesktop, CanLockPointer: true,
		}))

		peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
		pixels := make([]byte, 10*10*4)
		for i := 3; i < len(pixels); i += 4 {
			pixels[i] = 255
		}
		peer.conn.Send(&wire.CursorShape{Width: 10, Height: 10, HotX: 2, HotY: 3, Pixels: pixels})
		peer.conn.Send(&wire.CursorPosition{X: 20, Y: 15, Visible: true})

		app.WaitUntil(2*time.Second, func() bool {
			app.Advance(16 * time.Millisecond)
			c := app.FindMounted("id:remote-cursor")
			return c != nil && c.Frame.Origin.X == 76 && c.Frame.Origin.Y == 24
		})

		// Local OS cursor must stay visible in read-only mode.
		if got := app.Find("id:remote").Style.Cursor; got == core.CursorNone {
			t.Errorf("root cursor in read-only mode = CursorNone, want OS cursor visible")
		}

		// Mouse, wheel, key, and resize must all be suppressed; cursor stays at server pos.
		app.HoverAt("id:remote", core.Point{X: 200, Y: 100})
		app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
		app.MouseUpAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
		app.Wheel("id:remote", core.Point{X: 0, Y: 100}, core.Modifiers{})
		app.KeyCodeDown("KeyA")
		app.KeyCodeUp("KeyA")
		app.Resize(600, 300)
		app.Advance(resizeSettleDelay + 50*time.Millisecond)

		cur := app.FindMounted("id:remote-cursor")
		if cur.Frame.Origin.X != 76 || cur.Frame.Origin.Y != 24 {
			t.Errorf("local hover moved remote cursor in read-only mode: %+v, want (76,24)", cur.Frame.Origin)
		}
		expectNoInput(t, peer.received, 50*time.Millisecond)
	})

	t.Run("touch_pinch_zoom_works_while_readonly", func(t *testing.T) {
		dec := &fakeDecoders{codecs: []string{"h264"}}
		s, peer, _ := connectPipeInspect(t, dec, Config{ReadOnly: true}, wire.CapReadOnly)

		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			return View{
				Session: s,
				TestID:  "remote",
				Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
			}
		}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{
			OS: core.OSIOS, Idiom: core.IdiomPhone,
		}))

		peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
		pixels := make([]byte, 10*10*4)
		for i := 3; i < len(pixels); i += 4 {
			pixels[i] = 255
		}
		peer.conn.Send(&wire.CursorShape{Width: 10, Height: 10, Pixels: pixels})
		peer.conn.Send(&wire.CursorPosition{X: 80, Y: 50, Visible: true})
		app.WaitUntil(2*time.Second, func() bool {
			app.Advance(16 * time.Millisecond)
			c := app.FindMounted("id:remote-cursor")
			return c != nil && c.Frame.Size.Width == 20
		})

		// One-finger tap and drag must NOT send pointer events.
		fTap := app.Touch("id:remote", core.Point{X: 200, Y: 100})
		fTap.Lift()
		fDrag := app.Touch("id:remote", core.Point{X: 100, Y: 100})
		fDrag.Move(core.Point{X: 160, Y: 100})
		fDrag.Lift()

		// Two-finger pinch MUST zoom the picture (scaling cursor width above 20).
		f1 := app.Touch("id:remote", core.Point{X: 150, Y: 100})
		f2 := app.Touch("id:remote", core.Point{X: 250, Y: 100})
		f1.Move(core.Point{X: 100, Y: 100})
		f2.Move(core.Point{X: 300, Y: 100})
		f1.Lift()
		f2.Lift()
		app.Settle()

		cur := app.FindMounted("id:remote-cursor")
		if cur == nil || cur.Frame.Size.Width <= 20 {
			t.Errorf("pinch zoom did not zoom picture in read-only mode: cursor=%+v, want width > 20", cur)
		}
		expectNoInput(t, peer.received, 50*time.Millisecond)
	})
}

func TestViewReadOnlyReactiveToggle(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer, _ := connectPipeInspect(t, dec, Config{Width: 400, Height: 200, Scale: 1},
		wire.CapPointerDelta|wire.CapFiles)

	var ro *core.Signal[bool]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		ro = core.NewSignal(cx, false)
		return View{
			Session:  s,
			ReadOnly: ro.Get,
			TestID:   "remote",
			Style:    core.Style{FlexGrow: 1},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{
		OS: core.OSMacOS, Idiom: core.IdiomDesktop, CanLockPointer: true,
	}))

	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	pixels := make([]byte, 4*4*4)
	for i := 3; i < len(pixels); i += 4 {
		pixels[i] = 255
	}
	peer.conn.Send(&wire.CursorShape{Width: 4, Height: 4, Pixels: pixels})
	peer.conn.Send(&wire.CursorPosition{X: 20, Y: 20, Visible: true})
	app.WaitUntil(2*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		return app.Find("id:remote").Style.Cursor == core.CursorNone
	})

	// Hold a key and left mouse button while interactive.
	app.KeyCodeDown("KeyA")
	expectKey(t, peer.received, 0x04, true)
	app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
	expectPointer(t, peer.received, 80, 50, wire.ButtonLeft)

	// Switch to read-only: held key and button MUST be released before blocking input!
	app.Post(func() { ro.Set(true) })
	app.Settle()

	var sawKeyUp, sawBtnUp bool
	for !sawKeyUp || !sawBtnUp {
		select {
		case m := <-peer.received:
			switch m := m.(type) {
			case *wire.Key:
				if m.Usage == 0x04 && !m.Down {
					sawKeyUp = true
				}
			case *wire.Pointer:
				if m.Buttons == 0 {
					sawBtnUp = true
				}
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for release on read-only toggle: keyUp=%v btnUp=%v", sawKeyUp, sawBtnUp)
		}
	}
	if !s.ReadOnly() {
		t.Error("s.ReadOnly() = false after View.ReadOnly toggled true")
	}
	if got := app.Find("id:remote").Style.Cursor; got == core.CursorNone {
		t.Error("OS cursor still hidden after toggling read-only")
	}

	// Input and window resize while read-only send nothing.
	app.KeyCodeDown("KeyB")
	app.KeyCodeUp("KeyB")
	app.Wheel("id:remote", core.Point{X: 0, Y: 100}, core.Modifiers{})
	app.Resize(600, 300)
	app.Advance(resizeSettleDelay + 50*time.Millisecond)
	expectNoInput(t, peer.received, 50*time.Millisecond)

	// Switch back to interactive: settled Resize for 600x300 is sent and input resumes!
	app.Post(func() { ro.Set(false) })
	app.Settle()
	if s.ReadOnly() {
		t.Error("s.ReadOnly() = true after View.ReadOnly toggled false")
	}
	app.Advance(resizeSettleDelay + 20*time.Millisecond)
	v := nextMsg[*wire.View](t, peer.received)
	if v.Width != 600 || v.Height != 300 {
		t.Errorf("resumed Resize = %+v, want 600x300", v)
	}
	app.KeyCodeDown("KeyC")
	expectKey(t, peer.received, 0x06, true)
	app.KeyCodeUp("KeyC")
	expectKey(t, peer.received, 0x06, false)
}

func TestSessionViewReadOnlyHandshake(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	gotHello := make(chan *wire.Hello, 1)
	var pconn *wire.Conn

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return SessionView{
			Decoders: dec,
			ReadOnly: func() bool { return true },
			Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
				cli, srv := net.Pipe()
				go func() {
					conn, h, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
					if err == nil {
						pconn = conn
						gotHello <- h
					}
				}()
				return cli, nil
			},
			TestID: "sv",
			Style:  core.Style{Width: core.Pt(400), Height: core.Pt(200)},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
	t.Cleanup(func() {
		if pconn != nil {
			pconn.Close("done")
		}
	})

	var h *wire.Hello
	select {
	case h = <-gotHello:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SessionView handshake")
	}
	_ = app
	if !h.Capabilities.Has(wire.CapReadOnly) {
		t.Errorf("SessionView ReadOnly=true hello missing CapReadOnly: %#x", h.Capabilities)
	}
	if h.View != (wire.View{}) {
		t.Errorf("SessionView ReadOnly=true hello View = %+v, want zero", h.View)
	}
}
