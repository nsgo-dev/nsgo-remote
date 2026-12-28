package server_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// desk is a fake server with several displays: it lists them, shows one or
// all, and follows views with a journal of the modes it changed, as the
// host's journal does.
type desk struct {
	mu      sync.Mutex
	list    []server.DisplayInfo
	modes   map[string]string // each display's mode
	journal map[string]string // the modes before a session changed them
	shows   []string
	follows chan string
	fail    error // FollowDisplay fails with it
}

func newDesk() *desk {
	return &desk{
		list: []server.DisplayInfo{
			{ID: "a", Name: "Left", Width: 2560, Height: 1440, Scale: 2, Primary: true},
			{ID: "b", Name: "Right", X: 2560, Width: 1920, Height: 1080, Scale: 1},
		},
		modes:   map[string]string{"a": "2560x1440", "b": "1920x1080"},
		journal: map[string]string{},
		follows: make(chan string, 16),
	}
}

func (d *desk) Displays() ([]server.DisplayInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.list), nil
}

func (d *desk) Show(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if id != "" && id != server.AllDisplays && !slices.ContainsFunc(d.list, func(i server.DisplayInfo) bool { return i.ID == id }) {
		return errors.New("no such display")
	}
	d.shows = append(d.shows, id)
	return nil
}

func (d *desk) Follow(w, h int, scale float64) error {
	return errors.New("a desk with displays follows by ID")
}

func (d *desk) FollowDisplay(id string, w, h int, scale float64) error {
	d.mu.Lock()
	if d.fail != nil {
		defer d.mu.Unlock()
		d.follows <- "failed"
		return d.fail
	}
	if _, ok := d.journal[id]; !ok {
		d.journal[id] = d.modes[id]
	}
	d.modes[id] = fmt.Sprintf("%dx%d", w, h)
	d.mu.Unlock()
	d.follows <- fmt.Sprintf("%s %dx%d@%g", id, w, h, scale)
	return nil
}

func (d *desk) Restore() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	maps.Copy(d.modes, d.journal)
	clear(d.journal)
	return nil
}

func (d *desk) state() (modes, journal map[string]string, shows []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.modes), maps.Clone(d.journal), slices.Clone(d.shows)
}

func (d *desk) setList(list []server.DisplayInfo) {
	d.mu.Lock()
	d.list = list
	d.mu.Unlock()
}

// deskFixture is a server on a desk and a client hearing its displays.
func deskFixture(t *testing.T) (*fixture, *desk, *client.Session, chan client.DisplayList) {
	t.Helper()
	t.Cleanup(server.SetDisplayPoll(20 * time.Millisecond))
	f := newFixture()
	d := newDesk()
	f.server = server.New(server.Config{
		Capturer: f.capture, Encoders: f.encoders, Injector: f.injector,
		Display: d, Displays: d,
	})
	lists := make(chan client.DisplayList, 16)
	s, err := client.Connect(f.serve(), client.Config{
		Decoders: f.decoders, Presenter: f.present, Width: 1280, Height: 800, Scale: 2,
		OnDisplays: func(l client.DisplayList) { lists <- l },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return f, d, s, lists
}

// A client hears what has no effect as its session starts and as that changes.
func TestLimits(t *testing.T) {
	f, d := newFixture(), newDesk()
	gate := &gatedInjector{Injector: f.injector}
	fixed := &fixedDesk{desk: d}
	f.server = server.New(server.Config{Capturer: f.capture, Encoders: f.encoders, Injector: gate, Display: fixed, Displays: d})
	heard := make(chan client.Limits, 8)
	connect := func() *client.Session {
		s, err := client.Connect(f.serve(), client.Config{
			Decoders: f.decoders, Presenter: f.present, Width: 1014, Height: 1882, Scale: 2,
			OnLimits: func(l client.Limits) { heard <- l },
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	want := func(l client.Limits) {
		t.Helper()
		if got := receive(t, heard); got != l {
			t.Errorf("the client heard %+v, want %+v", got, l)
		}
	}
	s := connect()
	noFollow(t, d) // until the user answers
	if s.Limits() != (client.Limits{}) || len(heard) != 0 {
		t.Errorf("a session without limits heard %+v", s.Limits())
	}
	gate.watch(true)
	if got := receive(t, d.follows); got != "a 1014x1882@2" {
		t.Errorf("followed %s", got)
	}
	s.SelectDisplay(client.AllDisplays)
	want(client.Limits{NoResize: true})
	s.SelectDisplay("a")
	want(client.Limits{})
	receive(t, d.follows)

	// Asked again as the capture starts over, the user lets no input in.
	gate.watch(false)
	want(client.Limits{NoInput: true, NoResize: true})
	if modes, journal, _ := d.state(); modes["a"] != "2560x1440" || len(journal) != 0 {
		t.Errorf("shared for viewing only, the display has %v, journaled %v, want its own mode back", modes, journal)
	}
	s.Resize(1880, 1000, 2)
	noFollow(t, d)
	s.Close()
	receive(t, f.served)

	// The next user is asked anew, whatever the last one said.
	s = connect()
	noFollow(t, d)
	if got := s.Limits(); got != (client.Limits{}) {
		t.Errorf("a session whose user has yet to answer heard %+v", got)
	}
	gate.watch(false)
	want(client.Limits{NoInput: true, NoResize: true})
	noFollow(t, d)
	s.Close()
	receive(t, f.served)

	// A display with one mode.
	fixed.fixed.Store(true)
	s = connect()
	want(client.Limits{NoResize: true})
	gate.watch(false)
	want(client.Limits{NoInput: true, NoResize: true})
	if got := s.Limits(); got != (client.Limits{NoInput: true, NoResize: true}) {
		t.Errorf("Limits = %+v", got)
	}
}

type gatedInjector struct {
	server.Injector
	watch func(bool)
}

func (g *gatedInjector) WatchInput(f func(bool)) { g.watch = f }

type fixedDesk struct {
	*desk
	fixed atomic.Bool
}

func (d *fixedDesk) Fixed(string) bool { return d.fixed.Load() }

func noFollow(t *testing.T, d *desk) {
	t.Helper()
	select {
	case got := <-d.follows:
		t.Errorf("followed %s, want no display to", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestDisplaysSwitch(t *testing.T) {
	f, d, s, lists := deskFixture(t)
	if !s.CanSelectDisplay() {
		t.Fatal("a server with displays does not switch them")
	}
	l := receive(t, lists)
	if len(l.Displays) != 2 || l.Shown != "a" || l.Displays[1] != (client.Display{ID: "b", Name: "Right", X: 2560, Width: 1920, Height: 1080, Scale: 1}) {
		t.Fatalf("listed %+v, want both displays with the primary shown", l)
	}
	if got := s.Displays(); got.Shown != "a" || len(got.Displays) != 2 {
		t.Errorf("Displays() = %+v", got)
	}
	// Only the display shown follows the view.
	if got := receive(t, d.follows); got != "a 1280x800@2" {
		t.Errorf("followed %s, want the primary display", got)
	}
	if modes, journal, _ := d.state(); modes["b"] != "1920x1080" || len(journal) != 1 {
		t.Errorf("modes %v, journal %v: b changed or more than a journaled", modes, journal)
	}

	// Switching gives a its mode back and follows b alone.
	s.SelectDisplay("b")
	if got := receive(t, d.follows); got != "b 1280x800@2" {
		t.Errorf("followed %s after switching, want b", got)
	}
	if l := receive(t, lists); l.Shown != "b" {
		t.Errorf("shown %q after switching, want b", l.Shown)
	}
	if modes, journal, _ := d.state(); modes["a"] != "2560x1440" || len(journal) != 1 || journal["b"] != "1920x1080" {
		t.Errorf("after switching: modes %v, journal %v", modes, journal)
	}
	s.Resize(1600, 900, 1)
	if got := receive(t, d.follows); got != "b 1600x900@1" {
		t.Errorf("followed %s, want b", got)
	}

	// Showing all keeps every display's mode, restoring b's.
	s.SelectDisplay(client.AllDisplays)
	if l := receive(t, lists); l.Shown != client.AllDisplays {
		t.Errorf("shown %q, want all", l.Shown)
	}
	if modes, journal, _ := d.state(); modes["a"] != "2560x1440" || modes["b"] != "1920x1080" || len(journal) != 0 {
		t.Errorf("showing all: modes %v, journal %v", modes, journal)
	}
	s.Resize(1280, 720, 1)
	noFollow(t, d)

	// The primary display by its ID, then the session ends: every display
	// is as it was.
	s.SelectDisplay("a")
	if got := receive(t, d.follows); got != "a 1280x720@1" {
		t.Errorf("followed %s, want a", got)
	}
	receive(t, lists)
	s.Close()
	if err := receive(t, f.served); err != nil {
		t.Errorf("Serve: %v", err)
	}
	modes, journal, shows := d.state()
	if modes["a"] != "2560x1440" || modes["b"] != "1920x1080" || len(journal) != 0 {
		t.Errorf("after the session: modes %v, journal %v", modes, journal)
	}
	if want := []string{"", "b", server.AllDisplays, "a"}; !slices.Equal(shows, want) {
		t.Errorf("showed %q, want %q", shows, want)
	}
}

func TestDisplaysRefusedAndSame(t *testing.T) {
	_, d, s, lists := deskFixture(t)
	receive(t, lists)
	receive(t, d.follows)
	// A display the server does not list changes nothing, and the client
	// hears what is shown.
	s.SelectDisplay("gone")
	if l := receive(t, lists); l.Shown != "a" {
		t.Errorf("shown %q after a refused choice, want a", l.Shown)
	}
	// Choosing the primary display while it shows changes nothing either.
	s.SelectDisplay("a")
	if l := receive(t, lists); l.Shown != "a" {
		t.Errorf("shown %q, want a", l.Shown)
	}
	noFollow(t, d)
	if modes, journal, shows := d.state(); modes["a"] != "1280x800" || len(journal) != 1 || len(shows) != 1 {
		t.Errorf("modes %v, journal %v, shows %q: a refused or same choice changed something", modes, journal, shows)
	}
}

func TestDisplaysChange(t *testing.T) {
	_, d, _, lists := deskFixture(t)
	receive(t, lists)
	// The same displays are not sent again.
	select {
	case l := <-lists:
		t.Fatalf("listed %+v again unchanged", l)
	case <-time.After(80 * time.Millisecond):
	}
	d.setList([]server.DisplayInfo{{ID: "a", Name: "Left", Width: 2560, Height: 1440, Primary: true}})
	if l := receive(t, lists); len(l.Displays) != 1 {
		t.Errorf("after b went away: %+v", l)
	}
}

// A server picks the primary display back for each session, so one session's
// choice never outlives it.
func TestDisplaysEachSessionStartsOnPrimary(t *testing.T) {
	f, d, s, lists := deskFixture(t)
	receive(t, lists)
	receive(t, d.follows)
	s.SelectDisplay("b")
	receive(t, lists)
	receive(t, d.follows)
	s.Close()
	receive(t, f.served)
	s2, err := client.Connect(f.serve(), client.Config{Decoders: f.decoders, Width: 1280, Height: 800, Scale: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got := receive(t, d.follows); got != "a 1280x800@2" {
		t.Errorf("the next session followed %s, want the primary display", got)
	}
	if _, _, shows := d.state(); shows[len(shows)-1] != "" {
		t.Errorf("showed %q, want the primary display last", shows)
	}
}

// A client from before displays hears no list and sees the primary display,
// which alone follows its view.
func TestDisplaysOldClient(t *testing.T) {
	t.Cleanup(server.SetDisplayPoll(10 * time.Millisecond))
	f := newFixture()
	d := newDesk()
	f.server = server.New(server.Config{Capturer: f.capture, Encoders: f.encoders, Injector: f.injector, Display: d, Displays: d})
	conn, hello, err := wire.Open(f.serve(), wire.Hello{
		Codecs: []string{"h264"}, View: wire.View{Width: 1280, Height: 800, Scale: 2},
	}, wire.DefaultHeartbeats)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close("test")
	if !hello.Capabilities.Has(wire.CapDisplays) {
		t.Error("a server with displays does not announce them")
	}
	if got := receive(t, d.follows); got != "a 1280x800@2" {
		t.Errorf("followed %s, want the primary display", got)
	}
	got := make(chan wire.Message, 16)
	go func() {
		for {
			m, err := conn.Receive()
			if err != nil {
				return
			}
			got <- m
		}
	}()
	f.capture.frames <- &frame{n: 1, w: 64, h: 40, at: time.Now()}
	deadline := time.After(100 * time.Millisecond)
	for {
		select {
		case m := <-got:
			if _, ok := m.(*wire.DisplayList); ok {
				t.Fatal("a client from before displays was sent a display list")
			}
			continue
		case <-deadline:
		}
		break
	}
}

// A server from before displays leaves its client on its one picture.
func TestDisplaysOldServer(t *testing.T) {
	f := newFixture()
	s := f.connect(t, f.serve())
	if s.CanSelectDisplay() {
		t.Error("a server without displays switches them")
	}
	if err := s.SelectDisplay("b"); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("SelectDisplay: %v, want ErrUnsupported", err)
	}
	if l := s.Displays(); len(l.Displays) != 0 || l.Shown != "" {
		t.Errorf("Displays() = %+v", l)
	}
	if got := receive(t, f.display.follows); got != "1280x800@2" {
		t.Errorf("followed %s", got)
	}
}

// A Display without FollowDisplay follows only the primary display.
func TestDisplaysWithoutFollower(t *testing.T) {
	t.Cleanup(server.SetDisplayPoll(10 * time.Millisecond))
	f := newFixture()
	d := newDesk()
	f.server = server.New(server.Config{Capturer: f.capture, Encoders: f.encoders, Injector: f.injector, Display: f.display, Displays: d})
	lists := make(chan client.DisplayList, 16)
	s, err := client.Connect(f.serve(), client.Config{
		Decoders: f.decoders, Width: 1280, Height: 800, Scale: 2,
		OnDisplays: func(l client.DisplayList) { lists <- l },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := receive(t, f.display.follows); got != "1280x800@2" {
		t.Errorf("followed %s", got)
	}
	receive(t, lists)
	s.SelectDisplay("b")
	receive(t, lists)
	s.Resize(800, 600, 1)
	select {
	case got := <-f.display.follows:
		t.Errorf("followed %s showing b", got)
	case <-time.After(50 * time.Millisecond):
	}
	if n := f.display.restores.Load(); n != 1 {
		t.Errorf("%d restores, want one as the primary display stopped showing", n)
	}
}

// A display that cannot follow is told of once until the reason changes, and
// again once it follows or the session ends, which the error never does.
func TestDisplayError(t *testing.T) {
	f := newFixture()
	d := newDesk()
	heard := make(chan string, 16)
	f.server = server.New(server.Config{
		Capturer: f.capture, Encoders: f.encoders, Injector: f.injector,
		Display: d, Displays: d,
		OnDisplayError: func(err error) { heard <- fmt.Sprint(err) },
	})
	fail := func(err error) {
		d.mu.Lock()
		d.fail = err
		d.mu.Unlock()
	}
	for range 2 { // each session hears for itself
		fail(errors.New("no mode"))
		s := f.connect(t, f.serve())
		receive(t, d.follows)
		if got := receive(t, heard); got != "no mode" {
			t.Errorf("heard %q", got)
		}
		s.Resize(1000, 700, 2)
		receive(t, d.follows)
		s.Resize(1100, 700, 2)
		receive(t, d.follows)
		fail(errors.New("no monitor"))
		s.Resize(1200, 700, 2)
		receive(t, d.follows)
		if got := receive(t, heard); got != "no monitor" {
			t.Errorf("heard %q, want the new reason once the old repeated", got)
		}
		fail(nil)
		s.Resize(1300, 700, 2)
		if got := receive(t, d.follows); got != "a 1300x700@2" {
			t.Errorf("followed %s", got)
		}
		if got := receive(t, heard); got != "<nil>" {
			t.Errorf("heard %q as the display follows again", got)
		}
		fail(errors.New("no mode"))
		s.Resize(1400, 700, 2)
		receive(t, d.follows)
		if got := receive(t, heard); got != "no mode" {
			t.Errorf("heard %q", got)
		}
		s.Close()
		if err := receive(t, f.served); err != nil {
			t.Errorf("the session ended with %v", err)
		}
		if got := receive(t, heard); got != "<nil>" {
			t.Errorf("heard %q as the session ended", got)
		}
	}
	if len(heard) != 0 {
		t.Errorf("heard %q too", <-heard)
	}
}

// A client that keeps the display from then on gets it back in its own mode
// while the session goes on, and may have it follow again.
func TestDisplayKeptInSession(t *testing.T) {
	_, d, s, _ := deskFixture(t)
	if got := receive(t, d.follows); got != "a 1280x800@2" {
		t.Fatalf("followed %s", got)
	}
	if err := s.SetKeepDisplay(true); err != nil {
		t.Fatal(err)
	}
	if err := s.Resize(800, 600, 1); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Resize = %v while the display is kept", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		modes, journal, _ := d.state()
		if modes["a"] == "2560x1440" && len(journal) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the display has %v, journaled %v, want its own mode back", modes, journal)
		}
		time.Sleep(time.Millisecond)
	}
	s.SelectDisplay("b")
	noFollow(t, d)
	if err := s.SetKeepDisplay(false); err != nil {
		t.Fatal(err)
	}
	s.Resize(1000, 700, 2)
	if got := receive(t, d.follows); got != "b 1000x700@2" {
		t.Errorf("followed %s", got)
	}
	s.Close()
}
