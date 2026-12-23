package main

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/host"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

var desktopMac = nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop})

// original is the fake display's mode before a session, and view the
// client's, which the display follows.
var (
	original = host.DisplayMode{Width: 1920, Height: 1080, Scale: 1, Refresh: 60}
	view     = host.DisplayMode{Width: 1280, Height: 800, Scale: 2, Refresh: 60}
)

// fakeDisplay is one display's mode in memory.
type fakeDisplay struct {
	mu   sync.Mutex
	m    host.DisplayMode
	fail error // Follow fails with it
}

func (d *fakeDisplay) Modes() (map[string]host.DisplayMode, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return map[string]host.DisplayMode{"main": d.m}, nil
}

func (d *fakeDisplay) Follow(w, h int, scale float64) error {
	d.mu.Lock()
	err := d.fail
	d.mu.Unlock()
	if err != nil {
		return err
	}
	return d.Set("main", host.DisplayMode{Width: w, Height: h, Scale: scale, Refresh: 60})
}

func (d *fakeDisplay) Set(_ string, m host.DisplayMode) error {
	d.mu.Lock()
	d.m = m
	d.mu.Unlock()
	return nil
}

func (d *fakeDisplay) mode() host.DisplayMode {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.m
}

type (
	idleCapturer struct{}
	noEncoders   struct{}
	noInjector   struct{}
	noPresenter  struct{}
)

func (noPresenter) Picture(image.Image)            {}
func (noPresenter) CursorShape(client.CursorShape) {}
func (noPresenter) CursorPosition(int, int, bool)  {}

func (idleCapturer) Next(ctx context.Context) (server.Frame, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (noEncoders) Codecs() []string                             { return []string{"h264"} }
func (noEncoders) New(string, int, int) (server.Encoder, error) { return nil, errors.ErrUnsupported }
func (noInjector) Key(uint16, bool)                             {}
func (noInjector) Text(string)                                  {}
func (noInjector) Pointer(int, int, server.Buttons)             {}
func (noInjector) Wheel(int, int)                               {}

// stateDir puts the user's state directory, which holds the journal, in a
// temporary directory.
func stateDir(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"HOME", "XDG_STATE_HOME", "LOCALAPPDATA"} {
		t.Setenv(v, dir)
	}
}

// serverApp starts the app on desktop with the server on a fake display,
// its journal in a temporary directory.
func serverApp(t *testing.T, storage map[string]string, opts ...nsgotest.Option) (*nsgotest.App, *fakeDisplay) {
	t.Helper()
	stateDir(t)
	d := &fakeDisplay{m: original}
	return serverAppOn(t, d, storage, opts...), d
}

func serverAppOn(t *testing.T, d *fakeDisplay, storage map[string]string, opts ...nsgotest.Option) *nsgotest.App {
	t.Helper()
	old := platform
	platform = func() (server.Config, host.DisplayBackend, error) {
		return server.Config{Capturer: idleCapturer{}, Encoders: noEncoders{}, Injector: noInjector{}}, d, nil
	}
	t.Cleanup(func() { platform = old })
	opts = append([]nsgotest.Option{desktopMac, nsgotest.Storage(storage), nsgotest.Size(720, 520)}, opts...)
	app := nsgotest.StartApp(t, func(app *core.Scope) {
		app.SetLocale("en")
		App(app)
	}, opts...)
	return app
}

// freeAddress is an address on 127.0.0.1 nothing listens on.
func freeAddress(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func serverOn(address string) map[string]string {
	return map[string]string{"server": `{"version":0,"value":{"on":true,"address":"` + address + `"}}`}
}

func until(t *testing.T, app *nsgotest.App, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(wait); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		app.Settle()
	}
}

// connectClient starts a client session with the server at address.
func connectClient(t *testing.T, app *nsgotest.App, address string) *client.Session {
	t.Helper()
	var c net.Conn
	until(t, app, "the server to listen", func() bool {
		var err error
		c, err = net.Dial("tcp", address)
		return err == nil
	})
	s, err := client.Connect(c, client.Config{Decoders: fakeDecoders{}, Presenter: noPresenter{},
		Width: view.Width, Height: view.Height, Scale: view.Scale})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// trayMenu opens the tray icon's menu and returns its labels.
func trayMenu(app *nsgotest.App) []string {
	app.ClickTrayIndex(0, core.MouseButtonRight)
	app.Settle()
	var labels []string
	for _, item := range app.PopupMenu {
		labels = append(labels, item.Label)
	}
	return labels
}

func choose(app *nsgotest.App, label string) {
	trayMenu(app)
	app.ChoosePopup(label)
	app.Settle()
}

func TestServerFromTray(t *testing.T) {
	address := freeAddress(t)
	app, d := serverApp(t, map[string]string{"server": `{"version":0,"value":{"on":false,"address":"` + address + `"}}`})
	if _, err := net.Dial("tcp", address); err == nil {
		t.Fatal("the server listens while off")
	}
	choose(app, "Allow remote control of this computer")
	if v, _ := app.Storage().GetItem("server"); !strings.Contains(v, `"on":true`) {
		t.Fatalf("stored %s", v)
	}
	s := connectClient(t, app, address)
	until(t, app, "the display to follow the view", func() bool { return d.mode() == view })
	until(t, app, "the session in the tray's menu", func() bool {
		return strings.Contains(strings.Join(trayMenu(app), "|"), "Connected: 127.0.0.1")
	})
	app.ClosePopup()
	choose(app, "Disconnect")
	select {
	case <-s.Done():
	case <-time.After(wait):
		t.Fatal("Disconnect left the session running")
	}
	until(t, app, "the display restored", func() bool { return d.mode() == original })

	connectClient(t, app, address)
	until(t, app, "the display to follow the view", func() bool { return d.mode() == view })
	choose(app, "Allow remote control of this computer")
	until(t, app, "the server to stop and restore the display", func() bool {
		_, err := net.Dial("tcp", address)
		return err != nil && d.mode() == original
	})
}

func TestCloseKeepsServing(t *testing.T) {
	address := freeAddress(t)
	app, _ := serverApp(t, serverOn(address))
	if app.CloseWindow() {
		t.Fatal("the main window closed instead of hiding")
	}
	if show, _ := shown(app); show || app.Quits != 0 {
		t.Fatalf("after closing the window it shows %v, and the app quit %d times", show, app.Quits)
	}
	connectClient(t, app, address)
	choose(app, "Open NSGo Remote")
	if show, _ := shown(app); !show {
		t.Fatal("the tray's Open left the window hidden")
	}
	app.Find("text:Connections")
}

func TestQuitRestoresDisplay(t *testing.T) {
	address := freeAddress(t)
	app, d := serverApp(t, serverOn(address))
	s := connectClient(t, app, address)
	until(t, app, "the display to follow the view", func() bool { return d.mode() == view })
	app.RequestQuit(false)
	until(t, app, "the quit", func() bool { return app.Quits == 1 })
	if m := d.mode(); m != original {
		t.Errorf("after quitting the display is %+v, want %+v", m, original)
	}
	<-s.Done()
}

func TestStartRestoresJournal(t *testing.T) {
	stateDir(t)
	path, err := display.Path()
	if err != nil {
		t.Fatal(err)
	}
	// A killed app left its journal with the display following a view.
	d := &fakeDisplay{m: view}
	data, err := json.Marshal(map[string]host.DisplayMode{"main": original})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	app := serverAppOn(t, d, serverOn(freeAddress(t)))
	until(t, app, "the start to restore the journal", func() bool {
		_, err := os.Stat(path)
		return d.mode() == original && os.IsNotExist(err)
	})
}

func TestSettings(t *testing.T) {
	address := freeAddress(t)
	app, _ := serverApp(t, serverOn(address))
	app.Press("id:settings")
	app.Settle()
	settings := app.Surface("title:Settings")
	settings.Find("id:server")
	moved := freeAddress(t)
	_, port, _ := net.SplitHostPort(moved)
	settings.Clear("id:port:input")
	settings.Type("id:port:input", port)
	settings.Key("Enter")
	until(t, app, "the server to move", func() bool {
		c, err := net.Dial("tcp", moved)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	if v, _ := app.Storage().GetItem("server"); !strings.Contains(v, moved) {
		t.Fatalf("stored %s", v)
	}
}

// The settings say why the display does not follow the client, while its
// session lasts.
func TestDisplayErrorInSettings(t *testing.T) {
	stateDir(t)
	address := freeAddress(t)
	app := serverAppOn(t, &fakeDisplay{m: original, fail: errors.New("no mode")}, serverOn(address))
	app.Press("id:settings")
	app.Settle()
	settings := app.Surface("title:Settings")
	const why = "text:The display can't follow the client's window: no mode"
	s := connectClient(t, app, address)
	until(t, app, "the reason", func() bool { return settings.Exists(why) })
	s.Close()
	until(t, app, "the reason to go", func() bool { return !settings.Exists(why) })
}

// The settings turn virtual displays off and back on, keeping the choice.
func TestVirtualDisplaySetting(t *testing.T) {
	app, _ := serverApp(t, serverOn(freeAddress(t)))
	app.Press("id:settings")
	app.Settle()
	settings := app.Surface("title:Settings")
	settings.Press("id:virtualDisplay")
	until(t, app, "the setting to be stored", func() bool {
		v, _ := app.Storage().GetItem("server")
		return strings.Contains(v, `"noVirtualDisplay":true`)
	})
	settings.Press("id:virtualDisplay")
	until(t, app, "the setting to be stored", func() bool {
		v, _ := app.Storage().GetItem("server")
		return !strings.Contains(v, "noVirtualDisplay")
	})
}

// shown reports whether the app asked last to show the main window or to
// hide it, and whether it asked either.
func shown(app *nsgotest.App) (show, asked bool) {
	for _, r := range app.Window {
		switch r.Action {
		case nsgotest.WindowShow:
			show, asked = true, true
		case nsgotest.WindowHide:
			show, asked = false, true
		}
	}
	return show, asked
}

func TestShowsUnlessLaunchedAtLogin(t *testing.T) {
	app, _ := serverApp(t, nil)
	if show, _ := shown(app); !show {
		t.Error("a launch by the user leaves the main window hidden")
	}
	app, _ = serverApp(t, nil, nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop, LaunchedAtLogin: true}))
	if _, asked := shown(app); asked {
		t.Error("a launch at sign-in shows the main window")
	}
}
