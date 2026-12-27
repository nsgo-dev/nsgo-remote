package host

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// fakeDesk keeps two displays' modes in a file, so they outlive the server
// processes that change them as real displays do: a, the primary, and b.
type fakeDesk struct {
	path string
	mu   sync.Mutex
}

var deskModes = map[string]DisplayMode{
	"a": {Width: 2560, Height: 1440, Scale: 2, Refresh: 60},
	"b": {Width: 1920, Height: 1080, Scale: 1, Refresh: 60},
}

func (d *fakeDesk) Modes() (map[string]DisplayMode, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	data, err := os.ReadFile(d.path)
	if err != nil {
		return nil, err
	}
	var m map[string]DisplayMode
	err = json.Unmarshal(data, &m)
	return m, err
}

func (d *fakeDesk) Follow(w, h int, scale float64) error {
	return d.FollowDisplay("a", w, h, scale)
}

func (d *fakeDesk) FollowDisplay(id string, w, h int, scale float64) error {
	return d.Set(id, DisplayMode{Width: w, Height: h, Scale: scale, Refresh: 60})
}

func (d *fakeDesk) Set(id string, m DisplayMode) error {
	modes, err := d.Modes()
	if err != nil {
		modes = map[string]DisplayMode{}
	}
	modes[id] = m
	d.mu.Lock()
	defer d.mu.Unlock()
	data, _ := json.Marshal(modes)
	if err := os.WriteFile(d.path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(d.path+".new", d.path)
}

// deskDisplays lists the desk's displays and takes any choice of them.
type deskDisplays struct{}

func (deskDisplays) Displays() ([]server.DisplayInfo, error) {
	return []server.DisplayInfo{
		{ID: "a", Name: "Left", Width: 2560, Height: 1440, Scale: 2, Primary: true},
		{ID: "b", Name: "Right", X: 2560, Width: 1920, Height: 1080, Scale: 1},
	}, nil
}

func (deskDisplays) Show(string) error { return nil }

func deskPlatform(d *fakeDesk) func() (server.Config, DisplayBackend, error) {
	return func() (server.Config, DisplayBackend, error) {
		cfg := server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: injector{}, Displays: deskDisplays{}}
		return cfg, d, nil
	}
}

func useDesk(path string) { platform = deskPlatform(&fakeDesk{path: path}) }

// setupDesk puts the user's state directory and the fake desk in a
// temporary directory, and returns the desk and the journal's path.
func setupDesk(t *testing.T) (*fakeDesk, string) {
	dir := t.TempDir()
	for _, v := range []string{"HOME", "XDG_STATE_HOME", "LOCALAPPDATA"} {
		t.Setenv(v, dir)
	}
	d := &fakeDesk{path: dir + "/desk.json"}
	for id, m := range deskModes {
		d.Set(id, m)
	}
	journal, err := display.Path()
	if err != nil {
		t.Fatal(err)
	}
	return d, journal
}

func connectDesk(t *testing.T, stream net.Conn, set ...func(*client.Config)) (*client.Session, chan client.DisplayList) {
	t.Helper()
	lists := make(chan client.DisplayList, 16)
	cfg := client.Config{
		Decoders: decoders{}, Presenter: presenter{},
		Width: view.Width, Height: view.Height, Scale: view.Scale,
		OnDisplays: func(l client.DisplayList) { lists <- l },
	}
	for _, f := range set {
		f(&cfg)
	}
	s, err := client.Connect(stream, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, lists
}

// journaled returns the journal's modes, and the virtual displays standing
// in for displays.
func journaled(t *testing.T, path string) map[string]display.Mode {
	t.Helper()
	m, _ := readJournal(t, path)
	return m
}

func readJournal(t *testing.T, path string) (map[string]display.Mode, map[string]string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	var f struct {
		Modes   map[string]display.Mode
		Virtual map[string]string
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f.Modes, f.Virtual
}

func (d *fakeDesk) mode(t *testing.T, id string) DisplayMode {
	t.Helper()
	modes, err := d.Modes()
	if err != nil {
		t.Fatal(err)
	}
	return modes[id]
}

// Each display the client shows follows its view alone and is journaled
// alone; switching away and ending the session set back every display
// changed, and only those.
func TestServeFollowsShownDisplayOnly(t *testing.T) {
	d, journal := setupDesk(t)
	h := &Host{Platform: deskPlatform(d)}
	t.Cleanup(h.Stop)
	cli, srv := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background(), srv, "peer") }()
	s, lists := connectDesk(t, cli)
	waitFor(t, "a to follow", func() bool { return d.mode(t, "a") == view })
	if j := journaled(t, journal); len(j) != 1 || j["a"].Width != 2560 {
		t.Errorf("journal %v, want a's old mode alone", j)
	}
	if d.mode(t, "b") != deskModes["b"] {
		t.Errorf("b changed while a showed: %+v", d.mode(t, "b"))
	}
	for l := <-lists; l.Shown != "a"; l = <-lists {
	}
	s.SelectDisplay("b")
	waitFor(t, "b to follow", func() bool { return d.mode(t, "b") == view && d.mode(t, "a") == deskModes["a"] })
	if j := journaled(t, journal); len(j) != 1 || j["b"].Width != 1920 {
		t.Errorf("journal %v, want b's old mode alone", j)
	}
	s.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if modes, _ := d.Modes(); !maps.Equal(modes, deskModes) || exists(journal) {
		t.Errorf("after the session: %v, journal left %v", modes, exists(journal))
	}
}

// changeCounter counts the display changes a host asks for.
type changeCounter struct {
	DisplayBackend
	n *atomic.Int32
}

func (c changeCounter) Follow(int, int, float64) error { c.n.Add(1); return nil }
func (c changeCounter) FollowDisplay(string, int, int, float64) error {
	c.n.Add(1)
	return nil
}
func (c changeCounter) Set(string, DisplayMode) error { c.n.Add(1); return nil }

// With KeepDisplay, the host's or the client's, no display changes, whichever
// ones the client shows.
func TestServeKeepsDisplay(t *testing.T) {
	for _, c := range []struct{ host, client bool }{{false, false}, {true, false}, {false, true}} {
		keep := c.host || c.client
		d, _ := setupDesk(t)
		var changes atomic.Int32
		h := &Host{KeepDisplay: c.host, Platform: func() (server.Config, DisplayBackend, error) {
			cfg, modes, err := deskPlatform(d)()
			return cfg, changeCounter{modes, &changes}, err
		}}
		t.Cleanup(h.Stop)
		cli, srv := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- h.Serve(context.Background(), srv, "peer") }()
		s, lists := connectDesk(t, cli, func(cfg *client.Config) { cfg.KeepDisplay = c.client })
		for _, id := range []string{"b", client.AllDisplays, "a"} {
			s.SelectDisplay(id)
			for l := <-lists; l.Shown != id; l = <-lists {
			}
		}
		if !keep {
			waitFor(t, "a display to follow", func() bool { return changes.Load() > 0 })
		}
		s.Close()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if n := changes.Load(); keep && n != 0 {
			t.Errorf("%d display changes with KeepDisplay of %+v", n, c)
		}
	}
}

// A server killed while a display other than the primary follows the view
// leaves it journaled, and the next start sets it back.
func TestRestoreShownDisplayAfterKill(t *testing.T) {
	d, journal := setupDesk(t)
	cmd, stream := childEnv(t, childDesk+"="+d.path)
	s, lists := connectDesk(t, stream)
	waitFor(t, "the display list", func() bool { return len(lists) > 0 })
	s.SelectDisplay("b")
	waitFor(t, "b to follow", func() bool { return d.mode(t, "b") == view && d.mode(t, "a") == deskModes["a"] })
	cmd.Process.Kill()
	cmd.Wait()
	if j := journaled(t, journal); len(j) != 1 || j["b"] != (display.Mode{Width: 1920, Height: 1080, Scale: 1, Refresh: 60}) {
		t.Fatalf("after the kill the journal is %v, want b's old mode", j)
	}
	_, stream = childEnv(t, childDesk+"="+d.path)
	defer stream.Close()
	waitFor(t, "the journal to be restored", func() bool { return !exists(journal) })
	if modes, _ := d.Modes(); !maps.Equal(modes, deskModes) {
		t.Errorf("after the restart: %v, want %v", modes, deskModes)
	}
}
