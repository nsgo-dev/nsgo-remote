package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"image"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oneo-me/nsgo-remote/client"
	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/server"
)

// A test binary run with childArgs set is nsgo-remote on the fake display
// whose modes are in the file childDisplay names, or without one on the
// system's injection and displays.
const (
	childArgs    = "NSGO_REMOTE_TEST_ARGS"
	childDisplay = "NSGO_REMOTE_TEST_DISPLAY"
	childReal    = "NSGO_REMOTE_TEST_REAL"
)

func TestMain(m *testing.M) {
	if args, ok := os.LookupEnv(childArgs); ok {
		switch {
		case os.Getenv(childDisplay) != "":
			usePlatform(os.Getenv(childDisplay))
		case os.Getenv(childReal) == "":
			useSystem()
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		code := run(ctx, strings.Fields(args), os.Stdin, os.Stdout, os.Stderr)
		stop()
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// original is the fake display's mode before any session.
var original = display.Mode{Width: 1920, Height: 1080, Scale: 1, Refresh: 60}

// fakeDisplay keeps a display's mode in a file, so it outlives the server
// processes that change it as a real display does.
type fakeDisplay struct {
	path string
	mu   sync.Mutex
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

// useSystem puts nsgo-remote on the system's backends, with the capture and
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

// pipes is one end of a pair of pipes.
type pipes struct {
	io.Reader
	io.WriteCloser
	r io.Closer
}

func (p *pipes) Close() error { return errors.Join(p.WriteCloser.Close(), p.r.Close()) }

// serveStdio runs serve --stdio in the process and returns the client's end
// of its standard input and output and its exit code.
func serveStdio(t *testing.T) (*pipes, <-chan int) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	code := make(chan int, 1)
	go func() {
		code <- run(context.Background(), []string{"serve", "--stdio"}, inR, outW, io.Discard)
		inR.Close()
		outW.Close()
	}()
	return &pipes{Reader: outR, WriteCloser: inW, r: outR}, code
}

func exited(t *testing.T, code <-chan int) int {
	t.Helper()
	select {
	case c := <-code:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not exit")
		return -1
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"serve"}, {"serve", "--stdio", "--listen", ":1"}, {"serve", "--stdio", "x"}} {
		var out strings.Builder
		if code := run(context.Background(), args, nil, nil, &out); code != 2 {
			t.Errorf("run(%q) = %d, want 2", args, code)
		}
		if !strings.HasPrefix(out.String(), "usage: nsgo-remote") {
			t.Errorf("run(%q) printed %q, want the usage", args, out.String())
		}
	}
}

func TestListenAddr(t *testing.T) {
	for addr, want := range map[string]string{
		"5900":          "127.0.0.1:5900",
		":5900":         "127.0.0.1:5900",
		"0.0.0.0:5900":  "0.0.0.0:5900",
		"[::1]:5900":    "[::1]:5900",
		"localhost:590": "localhost:590",
	} {
		if got := listenAddr(addr); got != want {
			t.Errorf("listenAddr(%q) = %q, want %q", addr, got, want)
		}
	}
}

func TestRestoreAfterEnd(t *testing.T) {
	d, journal := setup(t)
	stream, code := serveStdio(t)
	s := connect(t, stream)
	followed(t, d, journal)
	s.Close()
	if c := exited(t, code); c != 0 {
		t.Errorf("serve exited with %d, want 0", c)
	}
	restored(t, d, journal)
}

func TestRestoreAfterBrokenStream(t *testing.T) {
	d, journal := setup(t)
	stream, code := serveStdio(t)
	connect(t, stream)
	followed(t, d, journal)
	stream.Close()
	exited(t, code)
	restored(t, d, journal)
}

// child starts nsgo-remote with args on the fake display at d.
func child(t *testing.T, d *fakeDisplay, args string) (*exec.Cmd, *pipes) {
	t.Helper()
	return childEnv(t, args, childDisplay+"="+d.path)
}

// childEnv starts nsgo-remote with args and env added to the test's.
func childEnv(t *testing.T, args string, env ...string) (*exec.Cmd, *pipes) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(append(os.Environ(), childArgs+"="+args), env...)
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
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd, &pipes{Reader: out, WriteCloser: in, r: out}
}

func TestRestoreAfterKill(t *testing.T) {
	d, journal := setup(t)
	cmd, stream := child(t, d, "serve --stdio")
	connect(t, stream)
	followed(t, d, journal)
	cmd.Process.Kill()
	cmd.Wait()
	if m := d.mode(t); m != view || !exists(journal) {
		t.Fatalf("after the kill the display is %+v with journal %v, want %+v journaled", m, exists(journal), view)
	}

	_, stream = child(t, d, "serve --stdio")
	waitFor(t, "the new server to restore the journal", func() bool { return !exists(journal) })
	restored(t, d, journal)
	stream.Close()
}

func TestListenRefusesSecond(t *testing.T) {
	d, journal := setup(t)
	logR, logW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	code := make(chan int, 1)
	go func() {
		code <- run(ctx, []string{"serve", "--listen", ":0"}, nil, nil, logW)
		logW.Close()
	}()
	logs := bufio.NewScanner(logR)
	var addr string
	for logs.Scan() {
		if a, ok := strings.CutPrefix(logs.Text(), "nsgo-remote: listening on "); ok {
			addr = a
			break
		}
	}
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("listening on %q, want 127.0.0.1", addr)
	}
	lines := make(chan string, 16)
	go func() {
		for logs.Scan() {
			lines <- logs.Text()
		}
		close(lines)
	}()

	dial := func() net.Conn {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	connect(t, dial())
	followed(t, d, journal)
	_, err := client.Connect(dial(), client.Config{Decoders: decoders{}, Presenter: presenter{}})
	var closed *client.ClosedError
	if !errors.As(err, &closed) || closed.Reason != server.ErrBusy.Error() {
		t.Errorf("the second client: %v, want refused as busy", err)
	}
	if line := <-lines; !strings.Contains(line, "refused") {
		t.Errorf("logged %q, want the refusal", line)
	}

	cancel()
	if c := exited(t, code); c != 0 {
		t.Errorf("serve exited with %d, want 0", c)
	}
	restored(t, d, journal)
}
