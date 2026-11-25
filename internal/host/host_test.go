package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oneo-me/nsgo-remote/client"
	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/server"
)

// A test binary run with childServe set is the app's server on the fake
// display whose modes are in the file childDisplay names, or without one on
// the system's injection and displays, and on its capture and encoding too
// with childReal set. It writes the address it listens on to standard output
// and stops once its first session ends or standard input does, as the
// platform tests wait for it to.
const (
	childServe   = "NSGO_REMOTE_TEST_SERVE"
	childDisplay = "NSGO_REMOTE_TEST_DISPLAY"
	childReal    = "NSGO_REMOTE_TEST_REAL"
)

func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(childServe); ok {
		switch {
		case os.Getenv(childDisplay) != "":
			usePlatform(os.Getenv(childDisplay))
		case os.Getenv(childReal) == "":
			useSystem()
		}
		os.Exit(serveChild())
	}
	os.Exit(m.Run())
}

func serveChild() int {
	var h Host
	ended := make(chan struct{})
	var once sync.Once
	var served atomic.Bool
	h.OnChange = func() {
		if h.State().Session != "" {
			served.Store(true)
		} else if served.Load() {
			once.Do(func() { close(ended) })
		}
	}
	h.OnError = func(err error) { fmt.Fprintln(os.Stderr, "session:", err) }
	if err := h.Start("127.0.0.1:0"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(h.State().Address)
	go func() {
		io.Copy(io.Discard, os.Stdin)
		once.Do(func() { close(ended) })
	}()
	<-ended
	h.Stop()
	return 0
}

// original is the fake display's mode before any session.
var original = display.Mode{Width: 1920, Height: 1080, Scale: 1, Refresh: 60}

// fakeDisplay keeps a display's mode in a file, so it outlives the server
// processes that change it as a real display does.
type fakeDisplay struct {
	path string
	mu   sync.Mutex
	// slow delays setting a mode, as a real display takes a while.
	slow time.Duration
}

func (d *fakeDisplay) Modes() (map[string]display.Mode, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	data, err := os.ReadFile(d.path)
	if err != nil {
		return nil, err
	}
	var m display.Mode
	err = json.Unmarshal(data, &m)
	return map[string]display.Mode{"main": m}, err
}

func (d *fakeDisplay) Follow(w, h int, scale float64) error {
	return d.Set("main", display.Mode{Width: w, Height: h, Scale: scale, Refresh: 60})
}

func (d *fakeDisplay) Set(id string, m display.Mode) error {
	time.Sleep(d.slow)
	d.mu.Lock()
	defer d.mu.Unlock()
	data, _ := json.Marshal(m)
	// Renaming into place keeps another process from reading half a mode.
	if err := os.WriteFile(d.path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(d.path+".new", d.path)
}

func (d *fakeDisplay) mode(t *testing.T) display.Mode {
	t.Helper()
	modes, err := d.Modes()
	if err != nil {
		t.Fatal(err)
	}
	return modes["main"]
}

// capturer never delivers a frame; encoders encode h264 and are never
// asked to.
type (
	capturer struct{}
	encoders struct{}
	injector struct{}
)

func (capturer) Next(ctx context.Context) (server.Frame, error) { <-ctx.Done(); return nil, ctx.Err() }
func (encoders) Codecs() []string                               { return []string{"h264"} }
func (encoders) New(string, int, int) (server.Encoder, error)   { return nil, errors.ErrUnsupported }
func (injector) Key(uint16, bool)                               {}
func (injector) Text(string)                                    {}
func (injector) Pointer(int, int, server.Buttons)               {}
func (injector) Wheel(int, int)                                 {}

// useSystem puts the server on the system's backends, with the capture and
// encoding the system may lack yet replaced by ones that send no picture.
func useSystem() {
	platform = func() (server.Config, display.Backend, error) {
		cfg, modes, err := backends()
		cfg.Capturer, cfg.Encoders = capturer{}, encoders{}
		return cfg, modes, err
	}
}

func usePlatform(displayPath string) {
	platform = func() (server.Config, display.Backend, error) {
		cfg := server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: injector{}}
		return cfg, &fakeDisplay{path: displayPath}, nil
	}
}

type (
	decoders  struct{}
	presenter struct{}
)

func (decoders) Codecs() []string                             { return []string{"h264"} }
func (decoders) New(string, int, int) (client.Decoder, error) { return nil, errors.ErrUnsupported }
func (presenter) Picture(image.Image)                         {}
func (presenter) CursorShape(client.CursorShape)              {}
func (presenter) CursorPosition(int, int, bool)               {}

// view is the client's view, which the fake display follows.
var view = display.Mode{Width: 1280, Height: 800, Scale: 2, Refresh: 60}

// setup puts the user's state directory and the fake display in a temporary
// directory, and returns the display and the journal's path.
func setup(t *testing.T) (*fakeDisplay, string) {
	dir := t.TempDir()
	for _, v := range []string{"HOME", "XDG_STATE_HOME", "LOCALAPPDATA"} {
		t.Setenv(v, dir)
	}
	d := &fakeDisplay{path: dir + "/display.json"}
	d.Set("main", original)
	usePlatform(d.path)
	journal, err := display.Path()
	if err != nil {
		t.Fatal(err)
	}
	return d, journal
}

func connect(t *testing.T, stream io.ReadWriteCloser) *client.Session {
	t.Helper()
	s, err := client.Connect(stream, client.Config{
		Decoders: decoders{}, Presenter: presenter{},
		Width: view.Width, Height: view.Height, Scale: view.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// waitFor waits until ok holds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// followed waits until the display follows the view and its old mode is in
// the journal.
func followed(t *testing.T, d *fakeDisplay, journal string) {
	t.Helper()
	waitFor(t, "the display to follow the view", func() bool { return d.mode(t) == view && exists(journal) })
}

func restored(t *testing.T, d *fakeDisplay, journal string) {
	t.Helper()
	if m := d.mode(t); m != original {
		t.Errorf("the display is %+v, want %+v restored", m, original)
	}
	if exists(journal) {
		t.Error("the journal is left after restoring")
	}
}

// start starts a host on the fake display, stopping it as the test ends.
func start(t *testing.T) *Host {
	t.Helper()
	h := &Host{}
	if err := h.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Stop)
	return h
}

func dial(t *testing.T, h *Host) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", h.State().Address)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// idle waits until h serves no session.
func idle(t *testing.T, h *Host) {
	t.Helper()
	waitFor(t, "the session to end", func() bool { return h.State().Session == "" })
}

func TestRestoreAfterEnd(t *testing.T) {
	d, journal := setup(t)
	h := start(t)
	s := connect(t, dial(t, h))
	followed(t, d, journal)
	if h.State().Session == "" {
		t.Error("the host reports no session")
	}
	s.Close()
	idle(t, h)
	restored(t, d, journal)
}

func TestRestoreAfterBrokenStream(t *testing.T) {
	d, journal := setup(t)
	h := start(t)
	c := dial(t, h)
	connect(t, c)
	followed(t, d, journal)
	c.Close()
	idle(t, h)
	restored(t, d, journal)
}

func TestReconnectWhileRestoring(t *testing.T) {
	d, journal := setup(t)
	d.slow = 300 * time.Millisecond
	platform = func() (server.Config, display.Backend, error) {
		return server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: injector{}}, d, nil
	}
	h := start(t)
	s := connect(t, dial(t, h))
	followed(t, d, journal)
	s.Close()
	// The client reconnects at once, while the display is restored.
	connect(t, dial(t, h))
	followed(t, d, journal)
}

func TestEndSession(t *testing.T) {
	d, journal := setup(t)
	h := start(t)
	s := connect(t, dial(t, h))
	followed(t, d, journal)
	h.EndSession()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the client's session did not end")
	}
	idle(t, h)
	restored(t, d, journal)
	if !h.State().Listening {
		t.Error("ending the session stopped listening")
	}
	connect(t, dial(t, h)).Close()
}

func TestStopEndsSession(t *testing.T) {
	d, journal := setup(t)
	var changes atomic.Int32
	h := &Host{OnChange: func() { changes.Add(1) }}
	if err := h.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	address := h.State().Address
	s := connect(t, dial(t, h))
	followed(t, d, journal)
	h.Stop()
	restored(t, d, journal)
	if st := h.State(); st.Listening || st.Session != "" {
		t.Errorf("stopped, the host is %+v", st)
	}
	<-s.Done()
	if _, err := net.Dial("tcp", address); err == nil {
		t.Error("the host still listens after stopping")
	}
	if changes.Load() < 3 {
		t.Errorf("%d changes, want listening, the session and its end", changes.Load())
	}
	if err := h.Start(address); err != nil {
		t.Fatalf("starting again: %v", err)
	}
	h.Stop()
}

func TestStartOnTakenAddress(t *testing.T) {
	setup(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var h Host
	if err := h.Start(l.Addr().String()); err == nil {
		h.Stop()
		t.Fatal("started on a taken address")
	}
	if h.State().Listening {
		t.Error("the host listens after failing to")
	}
}

func TestRefusesSecond(t *testing.T) {
	d, journal := setup(t)
	h := start(t)
	connect(t, dial(t, h))
	followed(t, d, journal)
	session := h.State().Session
	_, err := client.Connect(dial(t, h), client.Config{Decoders: decoders{}, Presenter: presenter{}})
	var closed *client.ClosedError
	if !errors.As(err, &closed) || closed.Reason != server.ErrBusy.Error() {
		t.Errorf("the second client: %v, want refused as busy", err)
	}
	if s := h.State().Session; s != session {
		t.Errorf("the session is %q after the refusal, want %q", s, session)
	}
	h.Stop()
	restored(t, d, journal)
}

// child starts the server in a process of its own on the fake display at d.
func child(t *testing.T, d *fakeDisplay) (*exec.Cmd, net.Conn) {
	t.Helper()
	return childEnv(t, childDisplay+"="+d.path)
}

// childEnv starts the server in a process of its own, with env added to
// the test's, and dials it.
func childEnv(t *testing.T, env ...string) (*exec.Cmd, net.Conn) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(append(os.Environ(), childServe+"=1"), env...)
	cmd.Stderr = t.Output()
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close(); cmd.Process.Kill(); cmd.Wait() })
	address, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("the server did not start: %v", err)
	}
	c, err := net.Dial("tcp", strings.TrimSpace(address))
	if err != nil {
		t.Fatal(err)
	}
	return cmd, c
}

func TestRestoreAfterKill(t *testing.T) {
	d, journal := setup(t)
	cmd, stream := child(t, d)
	connect(t, stream)
	followed(t, d, journal)
	cmd.Process.Kill()
	cmd.Wait()
	if m := d.mode(t); m != view || !exists(journal) {
		t.Fatalf("after the kill the display is %+v with journal %v, want %+v journaled", m, exists(journal), view)
	}

	// A new start restores the journal before it listens.
	_, stream = child(t, d)
	restored(t, d, journal)
	stream.Close()
}
