package main

import (
	"context"
	"image"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// wait is how long a test waits for a session's goroutines.
const wait = 5 * time.Second

// TestMain gives the platform the main thread under nsgo test -target.
func TestMain(m *testing.M) { nsgotest.Main(m) }

func TestStart(t *testing.T) { nsgotest.StartApp(t, App) }

// startConnections shows the connections in storage, recording which one
// Connect opened.
func startConnections(t *testing.T, saved string) (*nsgotest.App, *[]Connection) {
	t.Helper()
	var opened []Connection
	var storage map[string]string
	if saved != "" {
		storage = map[string]string{"connections": saved}
	}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		cx.SetLocale("en") // the tests read English words on any machine
		return ConnectionsView(cx, newConnections(cx), func(c Connection) { opened = append(opened, c) }, nil)
	}, nsgotest.Storage(storage), nsgotest.Size(720, 520))
	return app, &opened
}

func TestAddConnection(t *testing.T) {
	app, opened := startConnections(t, "")
	app.Find("text:No saved connections")
	app.Press("id:add")
	if app.Enabled("id:save") {
		t.Fatal("an empty connection can be saved")
	}
	app.Type("id:name", "PC")
	app.Type("id:address", "100.64.0.2")
	app.Type("id:port", "x")
	if app.Enabled("id:save") {
		t.Fatal("a port that is no number can be saved")
	}
	app.Clear("id:port")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	app.Find("text:100.64.0.2:47100")
	app.Press("role:button Connect")
	if len(*opened) != 1 || (*opened)[0].Address != "100.64.0.2:47100" {
		t.Fatalf("opened %+v", *opened)
	}
	if v, _ := app.Storage().GetItem("connections"); !strings.Contains(v, `"address":"100.64.0.2:47100"`) {
		t.Fatalf("stored %s", v)
	}
}

// TestConnectionClipboard saves a connection's clipboard setting and
// opens it with that setting, both ways by default.
func TestConnectionClipboard(t *testing.T) {
	app, opened := startConnections(t, `{"version":0,"value":[{"id":"a","name":"Mac","address":"mac:47100"}]}`)
	app.Press("connection:a >> label:Edit")
	app.Find("text:Both ways")
	app.Press("id:clipboard")
	app.Press("role:option From the server only")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	if v, _ := app.Storage().GetItem("connections"); !strings.Contains(v, `"clipboard":3`) {
		t.Fatalf("stored %s", v)
	}
	app.Press("role:button Connect")
	if len(*opened) != 1 || (*opened)[0].Clipboard != client.ClipboardServerToClient {
		t.Fatalf("opened %+v", *opened)
	}
	app.Press("connection:a >> label:Edit")
	app.Find("text:From the server only")
}

// TestConnectionCodec saves the codec a connection forces and opens it
// with that codec, none forced by default.
func TestConnectionCodec(t *testing.T) {
	app, opened := startConnections(t, `{"version":0,"value":[{"id":"a","name":"Mac","address":"mac:47100"}]}`)
	app.Press("connection:a >> label:Edit")
	app.Find("text:Automatic")
	app.Press("id:codec")
	app.Press("role:option HEVC")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	if v, _ := app.Storage().GetItem("connections"); !strings.Contains(v, `"codec":"hevc"`) {
		t.Fatalf("stored %s", v)
	}
	app.Press("role:button Connect")
	if len(*opened) != 1 || (*opened)[0].Codec != "hevc" {
		t.Fatalf("opened %+v", *opened)
	}
	app.Press("connection:a >> label:Edit")
	app.Find("text:HEVC")
}

// TestForcedCodecMissing says which end lacks a forced codec.
func TestForcedCodecMissing(t *testing.T) {
	t.Run("server", func(t *testing.T) {
		mac := Connection{ID: "m", Name: "Mac", Address: "mac:47100", Codec: "h264"}
		app, _ := startSession(t, mac, pipe(func(s net.Conn) {
			if conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"hevc"}}, wire.DefaultHeartbeats); err == nil {
				<-conn.Done()
			}
		}))
		app.WaitFor("text:The server can't encode H.264.", wait)
	})
	t.Run("client", func(t *testing.T) {
		mac := Connection{ID: "m", Name: "Mac", Address: "mac:47100", Codec: "av1"}
		app, _ := startSession(t, mac, pipe(func(s net.Conn) { s.Close() }))
		app.WaitFor("text:This device can't decode AV1.", wait)
	})
}

func TestEditAndDeleteConnection(t *testing.T) {
	app, _ := startConnections(t, `{"version":0,"value":[{"id":"a","name":"Mac","kind":"tcp","address":"[fd00::2]:7000"}]}`)
	app.Press("connection:a >> label:Edit")
	if v := app.Find("id:address").Text; v != "fd00::2" {
		t.Errorf("the address field shows %q", v)
	}
	app.Clear("id:name")
	app.Type("id:name", "Mac mini")
	app.Press("id:save")
	app.WaitFor("text:Mac mini", wait)
	app.Find("text:[fd00::2]:7000")
	app.Press("connection:a >> label:Delete")
	app.WaitFor("text:No saved connections", wait)
}

func TestCommandConnectionsDropped(t *testing.T) {
	saved := `{"version":0,"value":[{"id":"c","name":"Shell","kind":"command","command":"ssh mac nsgo-remote serve --stdio"},` +
		`{"id":"t","name":"Tunnel","kind":"tcp","address":"10.0.0.2:5900"}]}`
	app, _ := startConnections(t, saved)
	app.Find("text:Tunnel")
	if app.Exists("text:Shell") {
		t.Fatal("a command connection shows")
	}
}

// fakeDecoders decode every unit into a picture of the unit's size.
type fakeDecoders struct{}

func (fakeDecoders) Codecs() []string { return []string{"h264"} }
func (fakeDecoders) New(_ string, w, h int) (client.Decoder, error) {
	return fakeDecoder{image.NewRGBA(image.Rect(0, 0, w, h))}, nil
}

type fakeDecoder struct{ img *image.RGBA }

func (d fakeDecoder) Decode([]byte) (image.Image, error) { return d.img, nil }
func (fakeDecoder) Close() error                         { return nil }

// startSession shows c's session window, its streams opened by open, until
// close closes it.
func startSession(t *testing.T, c Connection, open func(ctx context.Context, c Connection) (io.ReadWriteCloser, error), opts ...nsgotest.Option) (app *nsgotest.App, close func()) {
	t.Helper()
	oldOpen, oldDecoders := openStream, decoders
	openStream, decoders = open, fakeDecoders{}
	t.Cleanup(func() { openStream, decoders = oldOpen, oldDecoders })
	var shown *core.Signal[bool]
	app = nsgotest.Start(t, func(cx *core.Scope) core.Node {
		cx.SetLocale("en")
		shown = core.NewSignal(cx, true)
		return core.Show{When: shown.Get, Then: func(cx *core.Scope) core.Node { return SessionWindow(cx, c) }}
	}, append([]nsgotest.Option{nsgotest.Size(800, 600)}, opts...)...)
	return app, func() {
		app.Post(func() { shown.Set(false) })
		app.Settle()
	}
}

// pipe opens a stream whose server end serve runs on.
func pipe(serve func(net.Conn)) func(context.Context, Connection) (io.ReadWriteCloser, error) {
	return func(context.Context, Connection) (io.ReadWriteCloser, error) {
		c, s := net.Pipe()
		go serve(s)
		return c, nil
	}
}

var mac = Connection{ID: "m", Name: "Mac", Address: "mac:47100"}

func TestSessionShowsAndEndsWithReason(t *testing.T) {
	end := make(chan struct{})
	var sessions atomic.Int32
	app, _ := startSession(t, mac, pipe(func(s net.Conn) {
		n := sessions.Add(1)
		conn, hello, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
		if err != nil {
			t.Error(err)
			return
		}
		if hello.View.Width == 0 || hello.View.Height == 0 {
			t.Errorf("the client sent a view of %dx%d", hello.View.Width, hello.View.Height)
		}
		if n > 1 {
			return // the session after Reconnect lasts
		}
		<-end
		conn.Close("the server is shutting down")
	}))
	app.WaitFor("id:session", wait)
	close(end)
	app.WaitFor("text:The server ended the session: the server is shutting down", wait)
	app.Press("role:button Reconnect")
	app.WaitFor("id:session", wait)
}

func TestSessionRefused(t *testing.T) {
	app, _ := startSession(t, mac, pipe(func(s net.Conn) { wire.Refuse(s, "server: a session is already running") }))
	app.WaitFor("text:The server refused the session: server: a session is already running", wait)
}

func TestTCPRefused(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	app, _ := startSession(t, Connection{ID: "t", Name: "PC", Address: address}, openStream)
	app.WaitFor("text:"+address+" refused the connection.", wait)
}

func TestTCPSession(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	closed := make(chan error, 1)
	go func() {
		s, err := l.Accept()
		if err != nil {
			return
		}
		conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
		if err != nil {
			closed <- err
			return
		}
		<-conn.Done()
		closed <- conn.Err()
	}()
	app, close := startSession(t, Connection{ID: "t", Name: "PC", Address: l.Addr().String()}, openStream)
	app.WaitFor("id:session", wait)
	close()
	select {
	case <-closed:
	case <-time.After(wait):
		t.Fatal("closing the window left the session running")
	}
}

func TestSessionStatsMenuAndShortcut(t *testing.T) {
	for name, os := range map[string]core.OS{"macOS": core.OSMacOS, "Windows": core.OSWindows} {
		t.Run(name, func(t *testing.T) { testSessionStats(t, os) })
	}
}

func testSessionStats(t *testing.T, os core.OS) {
	app, _ := startSession(t, mac, pipe(func(s net.Conn) {
		conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
		if err != nil {
			t.Error(err)
			return
		}
		conn.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Key: true, Data: []byte{1}})
		for {
			if _, err := conn.Receive(); err != nil {
				return
			}
		}
	}), nsgotest.Environment(core.Environment{OS: os, Idiom: core.IdiomDesktop}))
	app.WaitFor("id:session", wait)
	if app.Exists("id:stats") {
		t.Fatal("the statistics show before they are asked for")
	}
	app.ChooseMenu("View", "Statistics")
	app.WaitFor("id:stats", wait)
	app.Find("text:Round trip")
	app.Find("text:Dropped frames")
	if got := app.Find("id:stats-codec").Text; got != "H.264" {
		t.Errorf("the codec shows as %q", got)
	}
	// The session's view leaves the shortcut to the menu.
	app.Focus("id:session")
	app.Key(statsKey)
	app.WaitForGone("id:stats", wait)
	app.Key(statsKey)
	app.WaitFor("id:stats", wait)
}

// A server of several displays gets a menu of them in the bar and the View
// menu, which switches the one shown; one of a single display gets none.
func TestSessionDisplays(t *testing.T) {
	selected := make(chan string, 4)
	twin := []wire.DisplayInfo{{ID: "a", Name: "LG", Primary: true}, {ID: "b", Name: "LG"}, {ID: "c", Name: "Built-in"}}
	app, _ := startSession(t, mac, pipe(func(s net.Conn) {
		conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}, Capabilities: wire.CapDisplays}, wire.DefaultHeartbeats)
		if err != nil {
			t.Error(err)
			return
		}
		conn.Send(&wire.DisplayList{Displays: twin, Shown: "a"})
		for {
			m, err := conn.Receive()
			if err != nil {
				return
			}
			if m, ok := m.(*wire.SelectDisplay); ok {
				selected <- m.ID
				conn.Send(&wire.DisplayList{Displays: twin, Shown: m.ID})
			}
		}
	}), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
	app.WaitFor("id:display", wait)
	// The menu names the display shown.
	app.Find("text:LG 1")
	app.Press("id:display")
	app.WaitFor("id:display-*", wait)
	app.Find("text:Built-in")
	app.Press("id:display-*")
	if id := receiveID(t, selected); id != client.AllDisplays {
		t.Errorf("chose %q, want all", id)
	}
	app.WaitUntil(wait, func() bool { return !app.Exists("id:display-*") && app.Exists("text:All displays") })
	app.ChooseMenu("View", "Display", "LG 2")
	if id := receiveID(t, selected); id != "b" {
		t.Errorf("chose %q from the View menu, want b", id)
	}
	app.WaitFor("text:LG 2", wait)
}

func receiveID(t *testing.T, c chan string) string {
	t.Helper()
	select {
	case id := <-c:
		return id
	case <-time.After(wait):
		t.Fatal("the server heard no choice")
		return ""
	}
}

func TestSessionOneDisplayNoMenu(t *testing.T) {
	app, _ := startSession(t, mac, pipe(func(s net.Conn) {
		conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}, Capabilities: wire.CapDisplays}, wire.DefaultHeartbeats)
		if err != nil {
			return
		}
		conn.Send(&wire.DisplayList{Displays: []wire.DisplayInfo{{ID: "a", Name: "LG", Primary: true}}, Shown: "a"})
		<-conn.Done()
	}))
	app.WaitFor("id:session", wait)
	app.Advance(100 * time.Millisecond)
	if app.Exists("id:display") {
		t.Error("a server of one display has a display menu")
	}
}
