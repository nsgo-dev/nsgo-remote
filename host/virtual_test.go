package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// childVirtual names the file of a fake desk that makes virtual displays,
// for a child server.
const childVirtual = "NSGO_REMOTE_TEST_VIRTUAL"

// virtualDesk is a desk of two displays, a and b, each with two modes, and
// the virtual displays standing in for them, kept in a file so they
// outlive a killed server as a headless output does.
type virtualDesk struct {
	path string
	mu   sync.Mutex
	// opened are the displays capture opened, in order.
	opened []string
}

type virtualState struct {
	Modes   map[string]display.Mode
	Virtual map[string]display.Mode // by "virtual-" and the display's ID
}

var (
	virtualDeskModes = map[string]display.Mode{
		"a": {Width: 2560, Height: 1440, Scale: 2, Refresh: 60},
		"b": {Width: 1920, Height: 1080, Scale: 1, Refresh: 60},
	}
	// Each display's modes: its own and a smaller one the test's first view
	// fits.
	virtualDeskOffers = map[string][]display.Mode{
		"a": {virtualDeskModes["a"], {Width: 1280, Height: 800, Scale: 2, Refresh: 60}},
		"b": {virtualDeskModes["b"], {Width: 1280, Height: 800, Scale: 1, Refresh: 60}},
	}
)

func (d *virtualDesk) state() virtualState {
	d.mu.Lock()
	defer d.mu.Unlock()
	var s virtualState
	if data, err := os.ReadFile(d.path); err == nil {
		json.Unmarshal(data, &s)
	}
	if s.Modes == nil {
		s.Modes = map[string]display.Mode{}
	}
	if s.Virtual == nil {
		s.Virtual = map[string]display.Mode{}
	}
	return s
}

func (d *virtualDesk) update(f func(*virtualState) error) error {
	s := d.state()
	if err := f(&s); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	data, _ := json.Marshal(s)
	if err := os.WriteFile(d.path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(d.path+".new", d.path)
}

func (d *virtualDesk) Modes() (map[string]display.Mode, error) { return d.state().Modes, nil }

func (d *virtualDesk) Follow(id string, w, h int, scale float64) error {
	return d.update(func(s *virtualState) error {
		cur, ok := s.Modes[id]
		if !ok {
			return fmt.Errorf("no display %s", id)
		}
		offers := virtualDeskOffers[id]
		if i := display.Closest(offers, cur, w, h, scale); i >= 0 {
			s.Modes[id] = offers[i]
		}
		return nil
	})
}

func (d *virtualDesk) Set(id string, m display.Mode) error {
	return d.update(func(s *virtualState) error { s.Modes[id] = m; return nil })
}

func (d *virtualDesk) Fits(id string, w, h int, scale float64) (bool, error) {
	cur, ok := d.state().Modes[id]
	if !ok {
		return false, fmt.Errorf("no display %s", id)
	}
	return display.Fits(virtualDeskOffers[id], cur, w, h, scale), nil
}

func (d *virtualDesk) AddVirtual(id string, w, h int, scale float64) (string, error) {
	vid := "virtual-" + id
	return vid, d.update(func(s *virtualState) error {
		s.Virtual[vid] = display.Mode{Width: w, Height: h, Scale: scale, Refresh: 60}
		return nil
	})
}

func (d *virtualDesk) SetVirtual(vid string, w, h int, scale float64) error {
	return d.update(func(s *virtualState) error {
		if _, ok := s.Virtual[vid]; !ok {
			return errors.New("no such virtual display")
		}
		s.Virtual[vid] = display.Mode{Width: w, Height: h, Scale: scale, Refresh: 60}
		return nil
	})
}

func (d *virtualDesk) RemoveVirtual(id, vid string) error {
	return d.update(func(s *virtualState) error {
		delete(s.Virtual, "virtual-"+id)
		return nil
	})
}

// list lists the displays, a primary and b beside it, with the virtual
// displays beside them.
func (d *virtualDesk) list() ([]display.Info, error) {
	s := d.state()
	var list []display.Info
	x := 0.0
	for _, id := range []string{"a", "b"} {
		m := s.Modes[id]
		w, h := float64(m.Width)/m.Scale, float64(m.Height)/m.Scale
		list = append(list, display.Info{ID: id, Name: "Display " + id, Primary: id == "a",
			Bounds: display.Rect{X: x, W: w, H: h}, Width: m.Width, Height: m.Height, Scale: m.Scale})
		x += w
	}
	for _, vid := range slices.Sorted(maps.Keys(s.Virtual)) {
		m := s.Virtual[vid]
		list = append(list, display.Info{ID: vid, Name: "Virtual", Bounds: display.Rect{X: x, W: float64(m.Width), H: float64(m.Height)},
			Width: m.Width, Height: m.Height, Scale: m.Scale})
	}
	return list, nil
}

func (d *virtualDesk) captured() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.opened)
}

// platform returns the desk's backends: capture through a selector, as the
// systems' are, which notes the displays it opens.
func (d *virtualDesk) platform() (server.Config, DisplayBackend, error) {
	sel := display.NewSelector(d.list)
	cap := capture.NewShown(sel, func(id string, lead bool) (server.Capturer, error) {
		d.mu.Lock()
		d.opened = append(d.opened, id)
		d.mu.Unlock()
		return capturer{}, nil
	})
	cfg := server.Config{Capturer: cap, Encoders: encoders{}, Injector: injector{}, Displays: shownDisplays{sel}}
	return cfg, displayFromInternal{d}, nil
}

func setupVirtualDesk(t *testing.T) (*virtualDesk, string) {
	dir := t.TempDir()
	for _, v := range []string{"HOME", "XDG_STATE_HOME", "LOCALAPPDATA"} {
		t.Setenv(v, dir)
	}
	d := &virtualDesk{path: dir + "/desk.json"}
	for id, m := range virtualDeskModes {
		d.Set(id, m)
	}
	journal, err := display.Path()
	if err != nil {
		t.Fatal(err)
	}
	return d, journal
}

func connectView(t *testing.T, stream net.Conn, v DisplayMode) (*client.Session, chan client.DisplayList) {
	t.Helper()
	lists := make(chan client.DisplayList, 64)
	s, err := client.Connect(stream, client.Config{
		Decoders: decoders{}, Presenter: presenter{},
		Width: v.Width, Height: v.Height, Scale: v.Scale,
		OnDisplays: func(l client.DisplayList) { lists <- l },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, lists
}

// odd is a view no display's mode fits.
var odd = DisplayMode{Width: 1334, Height: 876, Scale: 2}

func (d *virtualDesk) virtual(id string) display.Mode { return d.state().Virtual["virtual-"+id] }

func (d *virtualDesk) asBefore(t *testing.T, journal string) {
	t.Helper()
	waitFor(t, "the desk as it was", func() bool {
		s := d.state()
		return len(s.Virtual) == 0 && maps.Equal(s.Modes, virtualDeskModes) && !exists(journal)
	})
}

// A view no mode fits shows a virtual display of its size in the shown
// display's place, which follows the view, goes as the client switches
// away and as the session ends; a view a mode fits uses the mode.
func TestServeVirtualDisplay(t *testing.T) {
	d, journal := setupVirtualDesk(t)
	h := &Host{Platform: d.platform}
	t.Cleanup(h.Stop)
	cli, srv := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background(), srv, "peer") }()
	s, _ := connectView(t, cli, odd)
	waitFor(t, "a virtual display for a", func() bool { return d.virtual("a") == display.Mode{Width: 1334, Height: 876, Scale: 2, Refresh: 60} })
	waitFor(t, "capture of the virtual display", func() bool { return slices.Contains(d.captured(), "virtual-a") })
	if m, v := readJournal(t, journal); m["a"] != virtualDeskModes["a"] || v["a"] != "virtual-a" {
		t.Errorf("journal %v %v, want a's mode and its virtual display", m, v)
	}
	if got := d.state().Modes["a"]; got != virtualDeskModes["a"] {
		t.Errorf("a changed to %+v under its virtual display", got)
	}
	// The client sees a at the view's size, and no virtual display.
	waitFor(t, "a listed at the view's size", func() bool {
		l := s.Displays()
		return len(l.Displays) == 2 && l.Shown == "a" && l.Displays[0].ID == "a" && l.Displays[0].Width == 1334
	})

	s.Resize(1000, 700, 1)
	waitFor(t, "the virtual display to follow", func() bool { return d.virtual("a").Width == 1000 })
	s.Resize(1280, 800, 2)
	waitFor(t, "a's own mode to follow", func() bool {
		st := d.state()
		return len(st.Virtual) == 0 && st.Modes["a"].Width == 1280
	})
	s.Resize(odd.Width, odd.Height, odd.Scale)
	waitFor(t, "a virtual display again", func() bool { return d.virtual("a").Width == 1334 })

	// Switching restores a and gives b its own virtual display.
	s.SelectDisplay("b")
	waitFor(t, "b's virtual display alone", func() bool {
		st := d.state()
		return len(st.Virtual) == 1 && st.Virtual["virtual-b"].Width == 1334 && st.Modes["a"] == virtualDeskModes["a"]
	})
	waitFor(t, "capture of b's virtual display", func() bool { return slices.Contains(d.captured(), "virtual-b") })
	// All displays follow nothing.
	s.SelectDisplay(client.AllDisplays)
	waitFor(t, "no virtual display while all show", func() bool { return len(d.state().Virtual) == 0 })
	s.SelectDisplay("a")
	waitFor(t, "a's virtual display", func() bool { return d.virtual("a").Width == 1334 })
	// A pipe takes the client's goodbye only once the server is done.
	waitFor(t, "a listed at the view's size", func() bool {
		_, v := readJournal(t, journal)
		l := s.Displays()
		return v["a"] == "virtual-a" && l.Shown == "a" && len(l.Displays) == 2 && l.Displays[0].Width == 1334
	})
	s.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	d.asBefore(t, journal)
}

func TestServeVirtualDisplayBrokenStream(t *testing.T) {
	d, journal := setupVirtualDesk(t)
	h := &Host{Platform: d.platform}
	t.Cleanup(h.Stop)
	cli, srv := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background(), srv, "peer") }()
	connectView(t, cli, odd)
	waitFor(t, "a virtual display", func() bool { return d.virtual("a").Width == 1334 })
	cli.Close()
	<-done
	d.asBefore(t, journal)
}

// Turned off, virtual displays leave the view to the closest mode.
func TestServeNoVirtualDisplay(t *testing.T) {
	d, journal := setupVirtualDesk(t)
	h := &Host{Platform: d.platform, NoVirtualDisplay: true}
	t.Cleanup(h.Stop)
	cli, srv := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- h.Serve(context.Background(), srv, "peer") }()
	s, _ := connectView(t, cli, odd)
	waitFor(t, "a's closest mode", func() bool { return d.state().Modes["a"].Width == 1280 })
	if v := d.state().Virtual; len(v) != 0 {
		t.Errorf("virtual displays %v while turned off", v)
	}
	s.Close()
	<-done
	d.asBefore(t, journal)
}

// A server killed while a virtual display stands in leaves it journaled,
// and the next start removes it.
func TestRestoreVirtualDisplayAfterKill(t *testing.T) {
	d, journal := setupVirtualDesk(t)
	cmd, stream := childEnv(t, childVirtual+"="+d.path)
	connectView(t, stream, odd)
	waitFor(t, "a journaled virtual display", func() bool {
		_, v := readJournal(t, journal)
		return d.virtual("a").Width == 1334 && v["a"] == "virtual-a"
	})
	cmd.Process.Kill()
	cmd.Wait()
	if _, v := readJournal(t, journal); v["a"] != "virtual-a" || d.virtual("a").Width == 0 {
		t.Fatalf("after the kill: journal %v, desk %v", v, d.state().Virtual)
	}
	_, stream = childEnv(t, childVirtual+"="+d.path)
	defer stream.Close()
	d.asBefore(t, journal)
}
