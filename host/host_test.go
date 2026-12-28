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
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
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
	// childDesk names the file of a fake desk of two displays instead.
	childDesk = "NSGO_REMOTE_TEST_DESK"
	childReal = "NSGO_REMOTE_TEST_REAL"
	// childNoVirtual keeps the server on the displays' own modes.
	childNoVirtual = "NSGO_REMOTE_TEST_NO_VIRTUAL"
)

func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(childServe); ok {
		switch {
		case os.Getenv(childDesk) != "":
			useDesk(os.Getenv(childDesk))
		case os.Getenv(childVirtual) != "":
			platform = (&virtualDesk{path: os.Getenv(childVirtual)}).platform
		case os.Getenv(childDisplay) != "":
			usePlatform(os.Getenv(childDisplay))
		case os.Getenv(childReal) == "":
			useSystem()
		}
		os.Exit(runMain(serveChild))
	}
	os.Exit(runMain(m.Run))
}

// runMain runs the tests or a child server, on a platform that needs it
// beside an event loop on the main thread.
var runMain = func(run func() int) int { return run() }

func serveChild() int {
	h := Host{NoVirtualDisplay: os.Getenv(childNoVirtual) != ""}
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
var original = DisplayMode{Width: 1920, Height: 1080, Scale: 1, Refresh: 60}

// fakeDisplay keeps a display's mode in a file, so it outlives the server
// processes that change it as a real display does.
type fakeDisplay struct {
	path string
	mu   sync.Mutex
	// slow delays setting a mode, as a real display takes a while.
	slow time.Duration
}

func (d *fakeDisplay) Modes() (map[string]DisplayMode, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	data, err := os.ReadFile(d.path)
	if err != nil {
		return nil, err
	}
	var m DisplayMode
	err = json.Unmarshal(data, &m)
	return map[string]DisplayMode{"main": m}, err
}

func (d *fakeDisplay) Follow(w, h int, scale float64) error {
	return d.Set("main", DisplayMode{Width: w, Height: h, Scale: scale, Refresh: 60})
}

func (d *fakeDisplay) Set(id string, m DisplayMode) error {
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

func (d *fakeDisplay) mode(t *testing.T) DisplayMode {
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
	platform = func() (server.Config, DisplayBackend, error) {
		cfg, modes, err := backends()
		cfg.Capturer, cfg.Encoders = capturer{}, encoders{}
		if modes == nil {
			return cfg, nil, err
		}
		return cfg, displayFromInternal{modes}, err
	}
}

func usePlatform(displayPath string) {
	platform = func() (server.Config, DisplayBackend, error) {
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
var view = DisplayMode{Width: 1280, Height: 800, Scale: 2, Refresh: 60}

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
	platform = func() (server.Config, DisplayBackend, error) {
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

func fakePlatform(d *fakeDisplay) func() (server.Config, DisplayBackend, error) {
	return func() (server.Config, DisplayBackend, error) {
		return server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: injector{}}, d, nil
	}
}

func TestServeNormalAndSequential(t *testing.T) {
	d, journal := setup(t)
	var changes atomic.Int32
	h := &Host{
		Platform: fakePlatform(d),
		OnChange: func() { changes.Add(1) },
	}
	t.Cleanup(h.Stop)

	for _, addr := range []string{"client-1", "client-2"} {
		cli, srv := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- h.Serve(context.Background(), srv, addr) }()

		s := connect(t, cli)
		followed(t, d, journal)
		if got := h.State().Session; got != addr {
			t.Fatalf("State().Session = %q, want %q", got, addr)
		}
		if h.State().Listening {
			t.Error("State().Listening = true during direct Serve, want false")
		}
		s.Close()
		if err := <-done; err != nil {
			t.Fatalf("Serve(%s): %v", addr, err)
		}
		if got := h.State().Session; got != "" {
			t.Fatalf("after Serve(%s), State().Session = %q, want empty", addr, got)
		}
		restored(t, d, journal)
	}
	if changes.Load() < 4 {
		t.Errorf("OnChange called %d times, want at least 4", changes.Load())
	}
}

func TestServeRestoresLeftoverJournal(t *testing.T) {
	d, journal := setup(t)
	// Simulate a leftover journal from a crashed process.
	if err := display.NewJournal(journal, displayToInternal{d}).Follow(view.Width, view.Height, view.Scale); err != nil {
		t.Fatal(err)
	}
	if d.mode(t) != view || !exists(journal) {
		t.Fatalf("setup leftover journal failed: mode=%+v exists=%v", d.mode(t), exists(journal))
	}

	h := &Host{Platform: fakePlatform(d)}
	t.Cleanup(h.Stop)

	cli, srv := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background(), srv, "peer") }()

	// Connect with no initial view change so we can verify the leftover
	// journal was restored before the session started.
	s, err := client.Connect(cli, client.Config{Decoders: decoders{}, Presenter: presenter{}})
	if err != nil {
		t.Fatal(err)
	}
	restored(t, d, journal)
	s.Close()
	if err := <-done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	restored(t, d, journal)
}

func TestServeRefusesBusy(t *testing.T) {
	d, journal := setup(t)
	h := &Host{Platform: fakePlatform(d)}
	t.Cleanup(h.Stop)

	cli1, srv1 := net.Pipe()
	done1 := make(chan error, 1)
	go func() { done1 <- h.Serve(context.Background(), srv1, "first") }()
	s1 := connect(t, cli1)
	followed(t, d, journal)

	cli2, srv2 := net.Pipe()
	done2 := make(chan error, 1)
	go func() { done2 <- h.Serve(context.Background(), srv2, "second") }()

	_, err := client.Connect(cli2, client.Config{Decoders: decoders{}, Presenter: presenter{}})
	var closed *client.ClosedError
	if !errors.As(err, &closed) || closed.Reason != server.ErrBusy.Error() {
		t.Fatalf("second client error = %v, want ClosedError(%q)", err, server.ErrBusy.Error())
	}
	if err := <-done2; !errors.Is(err, server.ErrBusy) {
		t.Fatalf("second Serve error = %v, want server.ErrBusy", err)
	}
	if got := h.State().Session; got != "first" {
		t.Errorf("State().Session = %q after busy refusal, want %q", got, "first")
	}

	s1.Close()
	if err := <-done1; err != nil {
		t.Fatalf("first Serve: %v", err)
	}
	restored(t, d, journal)
}

func TestServeGracefulHandoff(t *testing.T) {
	d, journal := setup(t)
	d.slow = 300 * time.Millisecond
	h := &Host{Platform: fakePlatform(d)}
	t.Cleanup(h.Stop)

	cli1, srv1 := net.Pipe()
	done1 := make(chan error, 1)
	go func() { done1 <- h.Serve(context.Background(), srv1, "first") }()
	s1 := connect(t, cli1)
	followed(t, d, journal)

	// Client 1 disconnects while display restore takes 300ms; client 2 connects immediately.
	s1.Close()

	cli2, srv2 := net.Pipe()
	done2 := make(chan error, 1)
	go func() { done2 <- h.Serve(context.Background(), srv2, "second") }()

	s2 := connect(t, cli2)
	followed(t, d, journal)
	if got := h.State().Session; got != "second" {
		t.Errorf("State().Session = %q, want %q", got, "second")
	}

	if err := <-done1; err != nil {
		t.Fatalf("first Serve: %v", err)
	}
	s2.Close()
	if err := <-done2; err != nil {
		t.Fatalf("second Serve: %v", err)
	}
	restored(t, d, journal)
}

func TestServePlatformInitFailureRefuses(t *testing.T) {
	d, journal := setup(t)
	initErr := errors.New("no capture or encoding for linux yet")
	var fail atomic.Bool
	fail.Store(true)

	h := &Host{
		Platform: func() (server.Config, DisplayBackend, error) {
			if fail.Load() {
				return server.Config{}, nil, initErr
			}
			return fakePlatform(d)()
		},
	}
	t.Cleanup(h.Stop)

	cli, srv := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background(), srv, "peer") }()

	_, err := client.Connect(cli, client.Config{Decoders: decoders{}, Presenter: presenter{}})
	var closed *client.ClosedError
	if !errors.As(err, &closed) || closed.Reason != initErr.Error() {
		t.Fatalf("client error = %v, want ClosedError(%q)", err, initErr.Error())
	}
	if err := <-done; !errors.Is(err, initErr) {
		t.Fatalf("Serve error = %v, want %v", err, initErr)
	}

	// Once platform initialization succeeds, the same Host can serve normally.
	fail.Store(false)
	cli2, srv2 := net.Pipe()
	done2 := make(chan error, 1)
	go func() { done2 <- h.Serve(context.Background(), srv2, "peer-2") }()
	s2 := connect(t, cli2)
	followed(t, d, journal)
	s2.Close()
	if err := <-done2; err != nil {
		t.Fatalf("second Serve: %v", err)
	}
	restored(t, d, journal)
}

func TestServeStopWaitsAndRestores(t *testing.T) {
	d, journal := setup(t)
	d.slow = 250 * time.Millisecond
	h := &Host{Platform: fakePlatform(d)}

	cli, srv := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background(), srv, "peer") }()

	s := connect(t, cli)
	followed(t, d, journal)

	// Stop must end the active Serve session, wait for display restoration,
	// and return only once restored.
	h.Stop()
	restored(t, d, journal)
	if got := h.State().Session; got != "" {
		t.Errorf("after Stop, State().Session = %q, want empty", got)
	}
	<-s.Done()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Serve error after Stop = %v, want context.Canceled", err)
	}

	// Host remains reusable after Stop.
	d.slow = 0
	cli2, srv2 := net.Pipe()
	done2 := make(chan error, 1)
	go func() { done2 <- h.Serve(context.Background(), srv2, "peer-after-stop") }()
	s2 := connect(t, cli2)
	followed(t, d, journal)
	s2.Close()
	if err := <-done2; err != nil {
		t.Fatalf("Serve after Stop: %v", err)
	}
	restored(t, d, journal)
}

func TestServeEndSession(t *testing.T) {
	d, journal := setup(t)
	h := &Host{Platform: fakePlatform(d)}
	t.Cleanup(h.Stop)

	cli, srv := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background(), srv, "peer") }()

	s := connect(t, cli)
	followed(t, d, journal)

	h.EndSession()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("client session did not end after EndSession")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Serve error after EndSession = %v, want context.Canceled", err)
	}
	restored(t, d, journal)
}

type sasTestInjector struct {
	injector
	sas chan struct{}
}

func (s *sasTestInjector) SendSAS() { s.sas <- struct{}{} }

func TestHostSendSAS(t *testing.T) {
	t.Run("host_hook_overrides_injector", func(t *testing.T) {
		d, journal := setup(t)
		inj := &sasTestInjector{sas: make(chan struct{}, 1)}
		hookCh := make(chan struct{}, 1)
		h := &Host{
			Platform: func() (server.Config, DisplayBackend, error) {
				return server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: inj}, d, nil
			},
			SendSAS: func() { hookCh <- struct{}{} },
		}
		t.Cleanup(h.Stop)

		cli, srv := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- h.Serve(context.Background(), srv, "peer") }()

		s := connect(t, cli)
		followed(t, d, journal)
		if err := s.SendSAS(); err != nil {
			t.Fatalf("SendSAS: %v", err)
		}
		select {
		case <-hookCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Host.SendSAS")
		}
		select {
		case <-inj.sas:
			t.Error("injector SendSAS called when Host.SendSAS was set")
		default:
		}
		s.Close()
		if err := <-done; err != nil {
			t.Fatalf("Serve: %v", err)
		}
		restored(t, d, journal)
	})

	t.Run("falls_back_to_SASInjector", func(t *testing.T) {
		d, journal := setup(t)
		inj := &sasTestInjector{sas: make(chan struct{}, 1)}
		h := &Host{
			Platform: func() (server.Config, DisplayBackend, error) {
				return server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: inj}, d, nil
			},
		}
		t.Cleanup(h.Stop)

		cli, srv := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- h.Serve(context.Background(), srv, "peer") }()

		s := connect(t, cli)
		followed(t, d, journal)
		if err := s.SendSAS(); err != nil {
			t.Fatalf("SendSAS: %v", err)
		}
		select {
		case <-inj.sas:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for SASInjector.SendSAS")
		}
		s.Close()
		if err := <-done; err != nil {
			t.Fatalf("Serve: %v", err)
		}
		restored(t, d, journal)
	})
}

func TestHostSendFiles(t *testing.T) {
	d, journal := setup(t)
	h := &Host{Platform: fakePlatform(d)}
	t.Cleanup(h.Stop)
	if _, err := h.SendFiles([]string{journal}); !errors.Is(err, server.ErrNoSession) {
		t.Errorf("SendFiles before a session: %v", err)
	}
	cli, srv := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background(), srv, "peer") }()
	received := t.TempDir()
	ended := make(chan client.Transfer, 1)
	s, err := client.Connect(cli, client.Config{
		Decoders: decoders{}, Presenter: presenter{}, Width: view.Width, Height: view.Height, Scale: view.Scale,
		ReceiveDir: func() (string, error) { return received, nil },
		OnTransfer: func(tr client.Transfer) {
			if tr.Done {
				ended <- tr
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	followed(t, d, journal)
	waitFor(t, "the client to take files", h.CanSendFiles)
	src := filepath.Join(t.TempDir(), "notes.txt")
	os.WriteFile(src, []byte("notes"), 0o644)
	if _, err := h.SendFiles([]string{src}); err != nil {
		t.Fatal(err)
	}
	select {
	case tr := <-ended:
		if tr.Err != nil || !tr.Incoming {
			t.Errorf("the transfer ended as %+v", tr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the transfer never ended")
	}
	if b, _ := os.ReadFile(filepath.Join(received, "notes.txt")); string(b) != "notes" {
		t.Errorf("received %q", b)
	}
	s.Close()
	if err := <-done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if h.CanSendFiles() {
		t.Error("the host can send files with no session")
	}
	restored(t, d, journal)
}

// settlingCapturer takes a while to let go of the desktop, or never does.
type settlingCapturer struct {
	capturer
	settled chan struct{}
}

func (c settlingCapturer) Settle(ctx context.Context) error {
	select {
	case <-c.settled:
		return nil
	case <-ctx.Done():
		return errors.New("still held")
	}
}

// Stop returns once the desktop has back what a session held, or after a while
// from one that hangs, which OnError hears.
func TestStopSettles(t *testing.T) {
	d, _ := setup(t)
	old := settleWait
	settleWait = 200 * time.Millisecond
	t.Cleanup(func() { settleWait = old })
	c := settlingCapturer{settled: make(chan struct{})}
	errs := make(chan error, 1)
	h := &Host{
		OnError: func(err error) { errs <- err },
		Platform: func() (server.Config, DisplayBackend, error) {
			return server.Config{Capturer: c, Encoders: encoders{}, Injector: injector{}}, d, nil
		},
	}
	stop := func(began func()) time.Duration {
		if err := h.Start("127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		began()
		h.Stop()
		return time.Since(at)
	}
	if took := stop(func() {}); took < settleWait || took > 10*settleWait {
		t.Errorf("Stop took %v with a desktop that hangs, want about %v", took, settleWait)
	}
	select {
	case <-errs:
	default:
		t.Error("nobody heard that the desktop hangs")
	}
	letGo := func() { time.AfterFunc(50*time.Millisecond, func() { close(c.settled) }) }
	if took := stop(letGo); took < 50*time.Millisecond {
		t.Errorf("Stop took %v, before the desktop let go", took)
	}
	if len(errs) > 0 {
		t.Errorf("OnError heard %v", <-errs)
	}
}
