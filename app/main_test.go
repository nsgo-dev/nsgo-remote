package main

import (
	"context"
	"image"
	"net"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/oneo-me/nsgo-remote/client"
	"github.com/oneo-me/nsgo-remote/internal/wire"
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
		return ConnectionsView(cx, newConnections(cx), true, func(c Connection) { opened = append(opened, c) })
	}, nsgotest.Storage(storage), nsgotest.Size(720, 520))
	return app, &opened
}

func TestAddCommandConnection(t *testing.T) {
	app, opened := startConnections(t, "")
	app.Find("text:No saved connections")
	app.Press("id:add")
	if app.Enabled("id:save") {
		t.Fatal("an empty connection can be saved")
	}
	app.Type("id:name", "Mac")
	app.Type("id:command", "ssh mac nsgo-remote serve --stdio")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	app.Find("text:ssh mac nsgo-remote serve --stdio")
	app.Press("role:button Connect")
	if len(*opened) != 1 || (*opened)[0].Command != "ssh mac nsgo-remote serve --stdio" || (*opened)[0].Kind != KindCommand {
		t.Fatalf("opened %+v", *opened)
	}
	if v, _ := app.Storage().GetItem("connections"); !strings.Contains(v, `"command":"ssh mac nsgo-remote serve --stdio"`) {
		t.Fatalf("stored %s", v)
	}
}

func TestAddTCPConnection(t *testing.T) {
	app, _ := startConnections(t, "")
	app.Press("id:add")
	app.Type("id:name", "PC")
	app.Press("id:kind:tcp")
	app.Type("id:address", "pc.local")
	if app.Enabled("id:save") {
		t.Fatal("an address without a port can be saved")
	}
	app.Clear("id:address")
	app.Type("id:address", "pc.local:7000")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	app.Find("text:pc.local:7000")
	if v, _ := app.Storage().GetItem("connections"); strings.Contains(v, "command") {
		t.Fatalf("a TCP connection kept a command: %s", v)
	}
}

func TestEditAndDeleteConnection(t *testing.T) {
	app, _ := startConnections(t, `{"version":0,"value":[{"id":"a","name":"Mac","kind":"command","command":"ssh mac nsgo-remote serve --stdio"}]}`)
	app.Press("connection:a >> label:Edit")
	app.Clear("id:name")
	app.Type("id:name", "Mac mini")
	app.Press("id:save")
	app.WaitFor("text:Mac mini", wait)
	app.Press("connection:a >> label:Delete")
	app.WaitFor("text:No saved connections", wait)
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
func startSession(t *testing.T, c Connection, open func(ctx context.Context, c Connection) (stream, error)) (app *nsgotest.App, close func()) {
	t.Helper()
	oldOpen, oldDecoders := openStream, decoders
	openStream, decoders = open, fakeDecoders{}
	t.Cleanup(func() { openStream, decoders = oldOpen, oldDecoders })
	var shown *core.Signal[bool]
	app = nsgotest.Start(t, func(cx *core.Scope) core.Node {
		cx.SetLocale("en")
		shown = core.NewSignal(cx, true)
		return core.Show{When: shown.Get, Then: func(cx *core.Scope) core.Node { return SessionWindow(cx, c) }}
	}, nsgotest.Size(800, 600))
	return app, func() {
		app.Post(func() { shown.Set(false) })
		app.Settle()
	}
}

// pipe opens a stream whose server end serve runs on.
func pipe(serve func(net.Conn)) func(context.Context, Connection) (stream, error) {
	return func(context.Context, Connection) (stream, error) {
		c, s := net.Pipe()
		go serve(s)
		return tcpStream{c}, nil
	}
}

var mac = Connection{ID: "m", Name: "Mac", Kind: KindCommand, Command: "nsgo-remote serve --stdio"}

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

func TestCommandExits(t *testing.T) {
	line := "echo 'nsgo-remote: not found' >&2; exit 127"
	if runtime.GOOS == "windows" {
		line = "cmd /c echo nsgo-remote: not found 1>&2 & exit 127"
	}
	app, _ := startSession(t, Connection{ID: "c", Name: "Broken", Kind: KindCommand, Command: line}, openStream)
	app.WaitFor("text:The command exited with status 127.", wait)
	if d := app.Find("id:detail").Text; !strings.Contains(d, "nsgo-remote: not found") {
		t.Fatalf("detail %q", d)
	}
}

func TestCommandNotFound(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the shell runs commands elsewhere, and reports a missing one as status 127")
	}
	app, _ := startSession(t, Connection{ID: "c", Name: "Missing", Kind: KindCommand, Command: "nsgo-remote-missing serve"}, openStream)
	app.WaitFor(`text:/^The command couldn't run/`, wait)
}

func TestTCPRefused(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	app, _ := startSession(t, Connection{ID: "t", Name: "PC", Kind: KindTCP, Address: address}, openStream)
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
	app, close := startSession(t, Connection{ID: "t", Name: "PC", Kind: KindTCP, Address: l.Addr().String()}, openStream)
	app.WaitFor("id:session", wait)
	close()
	select {
	case <-closed:
	case <-time.After(wait):
		t.Fatal("closing the window left the session running")
	}
}
