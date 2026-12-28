//go:build unix

package portal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
	"github.com/nsgo-dev/nsgo-remote/internal/dbus/dbustest"
	"github.com/nsgo-dev/nsgo-remote/internal/inject"
	"github.com/nsgo-dev/nsgo-remote/internal/pipewire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// fakePortal answers a desktop portal's methods on a fake bus per
// connection, and receives streams without PipeWire.
type fakePortal struct {
	t *testing.T

	mu sync.Mutex
	// devices is what the user lets in, all if unset.
	devices *uint32
	// response is the Start request's response code; tokens are the
	// restore tokens Start hands out in turn.
	response uint32
	tokens   []string
	// noStreams is how many Starts succeed with a restore token but no
	// stream, whatever response is, before Start answers as usual.
	noStreams int
	calls     []*dbus.Message
	buses     []*dbustest.Bus
	conns     []*dbus.Conn
	streams   []*fakeStream
	opened    chan *fakeStream
	size      []any

	owners           map[string]bool
	clipboardVersion uint32
	clipboardEnabled bool
	requestClipErr   error
	selData          map[string][]byte
	selReadHook      func(mime string) (int, error)
	writeDone        chan writeDoneEvent
	transfers        map[uint32][]byte
	eisErr           error
	mappingID        string

	// hold is a member whose first call waits for answer before it is
	// answered, telling held; silent is one whose first request gets no
	// response, telling held once its call is answered.
	hold, silent string
	held         chan struct{}
	answer       chan struct{}
}

type writeDoneEvent struct {
	serial  uint32
	success bool
	data    []byte
}

type fakeStream struct {
	node   uint32
	cursor bool
	h      pipewire.Handler
	closed chan struct{}
	once   sync.Once
}

func (s *fakeStream) Close() { s.once.Do(func() { close(s.closed) }) }

func newFakePortal(t *testing.T) *fakePortal {
	return &fakePortal{
		t:                t,
		tokens:           []string{"token-1", "token-2"},
		opened:           make(chan *fakeStream, 4),
		size:             []any{int32(1280), int32(800)},
		clipboardVersion: 1,
		clipboardEnabled: true,
		selData:          map[string][]byte{},
		writeDone:        make(chan writeDoneEvent, 8),
		transfers:        map[uint32][]byte{},
	}
}

func (p *fakePortal) desktop(tokenPath string) *Desktop {
	d := newDesktop(tokenPath, p.dial)
	d.open = func(fd int, node uint32, cursor bool, h pipewire.Handler) (stream, error) {
		os.NewFile(uintptr(fd), "remote").Close()
		s := &fakeStream{node: node, cursor: cursor, h: h, closed: make(chan struct{})}
		p.mu.Lock()
		p.streams = append(p.streams, s)
		p.mu.Unlock()
		p.opened <- s
		return s, nil
	}
	if err := d.probe(); err != nil {
		p.t.Fatal(err)
	}
	return d
}

// record records m, holding it back if it is the call to hold.
func (p *fakePortal) record(m *dbus.Message) {
	p.mu.Lock()
	p.calls = append(p.calls, m)
	hold := m.Member == p.hold
	if hold {
		p.hold = ""
	}
	p.mu.Unlock()
	if hold {
		p.held <- struct{}{}
		<-p.answer
	}
}

// called returns the calls of member so far.
func (p *fakePortal) called(member string) []*dbus.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []*dbus.Message
	for _, m := range p.calls {
		if m.Member == member {
			out = append(out, m)
		}
	}
	return out
}

// members returns the members called so far, in order.
func (p *fakePortal) members() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, m := range p.calls {
		out = append(out, m.Member)
	}
	return out
}

func (p *fakePortal) dial() (*dbus.Conn, error) {
	bus, conn := dbustest.New(p.t)
	p.mu.Lock()
	if p.hold != "" {
		bus.Pool()
	}
	p.buses = append(p.buses, bus)
	p.conns = append(p.conns, conn)
	p.mu.Unlock()
	sender := "1_42"
	props := map[string]any{
		remoteDesktop + ".version":              uint32(2),
		remoteDesktop + ".AvailableDeviceTypes": uint32(7),
		screenCast + ".version":                 uint32(5),
		screenCast + ".AvailableSourceTypes":    uint32(7),
		screenCast + ".AvailableCursorModes":    uint32(7),
	}
	p.mu.Lock()
	if p.clipboardVersion > 0 {
		props[clipboardIface+".version"] = p.clipboardVersion
	}
	p.mu.Unlock()
	bus.Handle("org.freedesktop.DBus", "NameHasOwner", func(m *dbus.Message) (string, []any, error) {
		name, _ := m.Body[0].(string)
		p.mu.Lock()
		owned := p.owners[name]
		p.mu.Unlock()
		return "b", []any{owned}, nil
	})
	bus.Handle("org.freedesktop.DBus.Properties", "Get", func(m *dbus.Message) (string, []any, error) {
		v, ok := props[m.Body[0].(string)+"."+m.Body[1].(string)]
		if !ok {
			return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
		}
		return "v", []any{dbus.MakeVariant(v)}, nil
	})
	// respond answers a request with results after the call returns its
	// handle.
	respond := func(m *dbus.Message, code uint32, results map[string]any) (string, []any, error) {
		p.record(m)
		opts := m.Body[len(m.Body)-1].(map[string]any)
		tok := opts["handle_token"].(dbus.Variant).Value.(string)
		path := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + sender + "/" + tok)
		if results == nil {
			results = map[string]any{}
		}
		p.mu.Lock()
		silent := m.Member == p.silent
		if silent {
			p.silent = ""
		}
		p.mu.Unlock()
		if silent {
			defer func() { p.held <- struct{}{} }()
		} else {
			bus.Emit(path, requestIface, "Response", "ua{sv}", code, results)
		}
		return "o", []any{path}, nil
	}
	bus.Handle(remoteDesktop, "CreateSession", func(m *dbus.Message) (string, []any, error) {
		opts := m.Body[0].(map[string]any)
		tok := opts["session_handle_token"].(dbus.Variant).Value.(string)
		return respond(m, 0, map[string]any{"session_handle": dbus.MakeVariant("/org/freedesktop/portal/desktop/session/" + sender + "/" + tok)})
	})
	bus.Handle(remoteDesktop, "SelectDevices", func(m *dbus.Message) (string, []any, error) { return respond(m, 0, nil) })
	bus.Handle(screenCast, "SelectSources", func(m *dbus.Message) (string, []any, error) { return respond(m, 0, nil) })
	bus.Handle(remoteDesktop, "Start", func(m *dbus.Message) (string, []any, error) {
		p.mu.Lock()
		code := p.response
		tok := ""
		if len(p.tokens) > 0 {
			tok, p.tokens = p.tokens[0], p.tokens[1:]
		}
		size := p.size
		clipEnabled := p.clipboardEnabled
		mappingID := p.mappingID
		noStream := p.noStreams > 0
		if noStream {
			p.noStreams--
			code = 0
		}
		devices := uint32(3)
		if p.devices != nil {
			devices = *p.devices
		}
		p.mu.Unlock()
		streamProps := map[string]any{"source_type": dbus.MakeVariant(uint32(1))}
		if size != nil {
			streamProps["size"] = dbus.Variant{Sig: "(ii)", Value: size}
		}
		if mappingID != "" {
			streamProps["mapping_id"] = dbus.MakeVariant(mappingID)
		}
		results := map[string]any{
			"devices":       dbus.MakeVariant(devices),
			"restore_token": dbus.MakeVariant(tok),
			"streams": dbus.Variant{Sig: "a(ua{sv})", Value: []any{
				[]any{uint32(44), streamProps},
			}},
		}
		if noStream {
			delete(results, "streams")
		}
		if clipEnabled {
			results["clipboard_enabled"] = dbus.MakeVariant(true)
		}
		return respond(m, code, results)
	})
	bus.Handle(clipboardIface, "RequestClipboard", func(m *dbus.Message) (string, []any, error) {
		p.record(m)
		p.mu.Lock()
		err := p.requestClipErr
		p.mu.Unlock()
		return "", nil, err
	})
	bus.Handle(clipboardIface, "SetSelection", func(m *dbus.Message) (string, []any, error) {
		p.record(m)
		return "", nil, nil
	})
	bus.Handle(clipboardIface, "SelectionRead", func(m *dbus.Message) (string, []any, error) {
		p.record(m)
		mime, _ := m.Body[1].(string)
		p.mu.Lock()
		hook := p.selReadHook
		data, ok := p.selData[mime]
		p.mu.Unlock()
		if hook != nil {
			fd, err := hook(mime)
			if err != nil {
				return "", nil, err
			}
			return "h", []any{dbus.UnixFD(fd)}, nil
		}
		if !ok {
			return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.Failed", Message: "no " + mime}
		}
		r, w, err := os.Pipe()
		if err != nil {
			return "", nil, err
		}
		go func() {
			_, _ = w.Write(data)
			w.Close()
		}()
		defer r.Close()
		fd, err := syscall.Dup(int(r.Fd()))
		return "h", []any{dbus.UnixFD(fd)}, err
	})
	bus.Handle(clipboardIface, "SelectionWrite", func(m *dbus.Message) (string, []any, error) {
		p.record(m)
		serial, _ := m.Body[1].(uint32)
		r, w, err := os.Pipe()
		if err != nil {
			return "", nil, err
		}
		go func() {
			var buf []byte
			tmp := make([]byte, 4096)
			for {
				n, rerr := r.Read(tmp)
				if n > 0 {
					buf = append(buf, tmp[:n]...)
				}
				if rerr != nil {
					break
				}
			}
			r.Close()
			p.mu.Lock()
			p.transfers[serial] = buf
			p.mu.Unlock()
		}()
		defer w.Close()
		fd, err := syscall.Dup(int(w.Fd()))
		return "h", []any{dbus.UnixFD(fd)}, err
	})
	bus.Handle(clipboardIface, "SelectionWriteDone", func(m *dbus.Message) (string, []any, error) {
		p.record(m)
		serial, _ := m.Body[1].(uint32)
		ok, _ := m.Body[2].(bool)
		// Wait briefly for the pipe reader goroutine to capture EOF after the
		// client closed its write end before calling SelectionWriteDone.
		var data []byte
		if ok {
			eventually(p.t, "transfer bytes", func() bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				var found bool
				data, found = p.transfers[serial]
				return found
			})
		}
		p.writeDone <- writeDoneEvent{serial: serial, success: ok, data: data}
		return "", nil, nil
	})
	bus.Handle(remoteDesktop, "ConnectToEIS", func(m *dbus.Message) (string, []any, error) {
		p.record(m)
		p.mu.Lock()
		err := p.eisErr
		p.mu.Unlock()
		if err != nil {
			return "", nil, err
		}
		r, w, err := os.Pipe()
		if err != nil {
			return "", nil, err
		}
		defer r.Close()
		defer w.Close()
		fd, err := syscall.Dup(int(r.Fd()))
		return "h", []any{dbus.UnixFD(fd)}, err
	})
	bus.Handle(screenCast, "OpenPipeWireRemote", func(m *dbus.Message) (string, []any, error) {
		p.record(m)
		r, w, err := os.Pipe()
		if err != nil {
			return "", nil, err
		}
		defer r.Close()
		defer w.Close()
		fd, err := syscall.Dup(int(r.Fd()))
		return "h", []any{dbus.UnixFD(fd)}, err
	})
	for _, member := range []string{"NotifyPointerMotionAbsolute", "NotifyPointerMotion", "NotifyPointerButton", "NotifyPointerAxisDiscrete", "NotifyKeyboardKeycode", "NotifyKeyboardKeysym"} {
		bus.Handle(remoteDesktop, member, func(m *dbus.Message) (string, []any, error) {
			p.record(m)
			return "", nil, nil
		})
	}
	bus.Handle(sessionIface, "Close", func(m *dbus.Message) (string, []any, error) {
		p.record(m)
		return "", nil, nil
	})
	bus.Handle(requestIface, "Close", func(m *dbus.Message) (string, []any, error) {
		p.record(m)
		return "", nil, nil
	})
	return conn, nil
}

func option(m *dbus.Message, key string) any {
	opts := m.Body[len(m.Body)-1].(map[string]any)
	if v, ok := opts[key].(dbus.Variant); ok {
		return v.Value
	}
	return nil
}

// eventually waits for cond, failing after a while.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSessionAndRestoreToken(t *testing.T) {
	p := newFakePortal(t)
	tokenPath := filepath.Join(t.TempDir(), "state", "portal-restore-token")
	d := p.desktop(tokenPath)
	if d.rdVersion != 2 || d.cursorMode != cursorMetadata {
		t.Fatalf("probed version %d, cursor mode %d", d.rdVersion, d.cursorMode)
	}
	if d.Cursor() == nil {
		t.Fatal("no cursor with the metadata cursor mode")
	}
	capt := d.Capturer()

	for round, wantToken := range []any{nil, "token-1"} {
		ctx, cancel := context.WithCancel(context.Background())
		go capt.Next(ctx)
		s := <-p.opened
		if s.node != 44 || !s.cursor {
			t.Errorf("round %d opened node %d with cursor %v", round, s.node, s.cursor)
		}
		devices := p.called("SelectDevices")[round]
		if option(devices, "types") != uint32(3) || option(devices, "persist_mode") != uint32(2) || option(devices, "restore_token") != wantToken {
			t.Errorf("round %d selected devices with %v", round, devices.Body[1])
		}
		sources := p.called("SelectSources")[round]
		if option(sources, "types") != uint32(1) || option(sources, "cursor_mode") != uint32(4) || option(sources, "multiple") != false {
			t.Errorf("round %d selected sources with %v", round, sources.Body[1])
		}
		if start := p.called("Start")[round]; start.Body[0] != devices.Body[0] {
			t.Errorf("round %d started %v, not the session %v", round, start.Body[0], devices.Body[0])
		}
		cancel()
		<-s.closed
		eventually(t, "the session to close", func() bool { return len(p.called("Close")) == round+1 })
		if got := p.called("Close")[round].Path; got != devices.Body[0] {
			t.Errorf("round %d closed %v, not the session %v", round, got, devices.Body[0])
		}
		saved, _ := os.ReadFile(tokenPath)
		if want := []string{"token-1", "token-2"}[round]; string(saved) != want {
			t.Errorf("round %d saved the restore token %q, want %q", round, saved, want)
		}
	}
	if info, err := os.Stat(tokenPath); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Errorf("the restore token's file is %v, %v", info.Mode(), err)
	}
}

// checkClosed waits for the first n portal sessions to close, and checks
// that their connections did.
func (p *fakePortal) checkClosed(t *testing.T, n int) {
	t.Helper()
	eventually(t, "the sessions to close", func() bool { return len(p.called("Close")) >= n })
	starts, closes := p.called("Start"), p.called("Close")
	for i := range n {
		if closes[i].Path != starts[i].Body[0] {
			t.Errorf("close %d closed %v, not the session %v", i, closes[i].Path, starts[i].Body[0])
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// The first connection is the probe's.
	for i, conn := range p.conns[1 : n+1] {
		select {
		case <-conn.Done():
		default:
			t.Errorf("session %d left its connection open", i)
		}
	}
}

func TestRestoreWithoutMonitorAsksAgain(t *testing.T) {
	p := newFakePortal(t)
	p.noStreams = 1
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := p.desktop(tokenPath)
	d.canEIS = func() bool { return true }
	eis := &fakeEIS{}
	d.openEIS = func(_ context.Context, fd int, _ string) (eisInput, error) {
		os.NewFile(uintptr(fd), "eis").Close()
		return eis, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := d.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p.checkClosed(t, 1)
	if n := len(p.called("Close")); n != 1 {
		t.Errorf("closed %d sessions, want only the first", n)
	}
	devices := p.called("SelectDevices")
	if len(devices) != 2 || option(devices[0], "restore_token") != "stale" || option(devices[1], "restore_token") != nil {
		t.Errorf("selected devices with %v", devices)
	}
	if starts := p.called("Start"); len(starts) != 2 || starts[1].Body[0] != s.handle {
		t.Errorf("started %v, want the open session %v second", starts, s.handle)
	}
	if n := len(p.called("ConnectToEIS")); n != 1 {
		t.Errorf("connected to EIS %d times, want once", n)
	}
	if st := <-p.opened; st.node != 44 {
		t.Errorf("opened node %d", st.node)
	}
	if saved, _ := os.ReadFile(tokenPath); string(saved) != "token-2" {
		t.Errorf("saved the restore token %q, want the second session's", saved)
	}
}

func TestNoMonitorShared(t *testing.T) {
	for _, c := range []struct {
		name      string
		saved     string
		noStreams int
		response  uint32
		// want is the error's text, and wantTokens the restore token each
		// session selected devices with.
		want       string
		wantTokens []any
	}{
		{"without a token", "", 1, 0, "portal: the user shared no monitor", []any{nil}},
		{"again after a token", "stale", 2, 0, "portal: the user shared no monitor", []any{"stale", nil}},
		{"declined after a token", "stale", 1, 1, ErrDeclined.Error(), []any{"stale", nil}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newFakePortal(t)
			p.noStreams, p.response = c.noStreams, c.response
			tokenPath := filepath.Join(t.TempDir(), "token")
			if c.saved != "" {
				if err := os.WriteFile(tokenPath, []byte(c.saved), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			d := p.desktop(tokenPath)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := d.Capturer().Next(ctx); err == nil || err.Error() != c.want {
				t.Errorf("Next returned %v, want %s", err, c.want)
			}
			n := len(c.wantTokens)
			if got := len(p.called("Start")); got != n {
				t.Fatalf("started %d sessions, want %d", got, n)
			}
			p.checkClosed(t, n)
			if _, err := os.Stat(tokenPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("left the restore token's file, %v", err)
			}
			if got := len(p.called("OpenPipeWireRemote")); got != 0 {
				t.Errorf("opened PipeWire %d times", got)
			}

			// The next connection asks the user again.
			p.mu.Lock()
			p.response = 0
			p.mu.Unlock()
			if _, err := d.acquire(ctx); err != nil {
				t.Fatal(err)
			}
			for i, m := range p.called("SelectDevices") {
				want := any(nil)
				if i < n {
					want = c.wantTokens[i]
				}
				if got := option(m, "restore_token"); got != want {
					t.Errorf("session %d restored with %v, want %v", i, got, want)
				}
			}
		})
	}
}

func TestFramesAndCursor(t *testing.T) {
	p := newFakePortal(t)
	d := p.desktop(filepath.Join(t.TempDir(), "token"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	capt, curs := d.Capturer(), d.Cursor()
	frames := make(chan server.Frame, 1)
	go func() {
		f, err := capt.Next(ctx)
		if err != nil {
			t.Error(err)
		}
		frames <- f
	}()
	s := <-p.opened

	// An RGBx picture of 3 × 3 pixels, rows of 16 bytes, comes as BGRA of
	// 2 × 2.
	data := make([]byte, 16*3)
	for i := 0; i < len(data); i += 4 {
		data[i], data[i+1], data[i+2] = 1, 2, 3
	}
	s.h.Frame(pipewire.Format{Format: pipewire.FormatRGBx, Width: 3, Height: 3}, data, 16)
	f := (<-frames).(*capture.Frame)
	if f.Width != 2 || f.Height != 2 || f.Stride != 8 || f.Data[0] != 3 || f.Data[2] != 1 {
		t.Errorf("frame %dx%d stride %d starts %v", f.Width, f.Height, f.Stride, f.Data[:4])
	}
	f.Done()

	// A newer frame replaces one Next has not taken.
	s.h.Frame(pipewire.Format{Format: pipewire.FormatBGRx, Width: 4, Height: 2}, make([]byte, 32), 16)
	s.h.Frame(pipewire.Format{Format: pipewire.FormatBGRx, Width: 6, Height: 2}, make([]byte, 48), 24)
	if f, err := capt.Next(ctx); err != nil {
		t.Fatal(err)
	} else if w, _ := f.Size(); w != 6 {
		t.Errorf("Next returned a frame %d wide, not the newest", w)
	}

	cursors := make(chan server.CursorState, 8)
	go func() {
		for {
			st, err := curs.Next(ctx)
			if err != nil {
				return
			}
			cursors <- st
		}
	}()
	// A premultiplied half-transparent white pixel and a clear one.
	s.h.Cursor(pipewire.Cursor{Visible: true, X: 10, Y: 20, Bitmap: &pipewire.Bitmap{
		Format: pipewire.FormatRGBA, Width: 2, Height: 1, Stride: 8, HotX: 1, HotY: 0,
		Pixels: []byte{128, 128, 128, 128, 0, 0, 0, 0},
	}})
	st := <-cursors
	if st.Shape == nil || st.X != 10 || st.Y != 20 || !st.Visible || st.Shape.HotX != 1 || st.Shape.Pixels[0] != 255 || st.Shape.Pixels[3] != 128 {
		t.Errorf("cursor %+v shape %+v", st, st.Shape)
	}
	s.h.Cursor(pipewire.Cursor{Visible: true, X: 11, Y: 20})
	if st := <-cursors; st.Shape != nil || st.X != 11 || !st.Visible {
		t.Errorf("a moved cursor reports %+v", st)
	}
	// The same position again changes nothing; an empty bitmap hides it.
	s.h.Cursor(pipewire.Cursor{Visible: true, X: 11, Y: 20})
	s.h.Cursor(pipewire.Cursor{Visible: true, X: 11, Y: 20, Bitmap: &pipewire.Bitmap{Format: pipewire.FormatRGBA}})
	if st := <-cursors; st.Visible {
		t.Errorf("a hidden cursor reports %+v", st)
	}
	s.h.Cursor(pipewire.Cursor{Visible: true, X: 12, Y: 20})
	if st := <-cursors; st.Visible {
		t.Errorf("a hidden cursor that moved reports %+v", st)
	}
	s.h.Cursor(pipewire.Cursor{})
	if st := <-cursors; st.Visible {
		t.Errorf("a cursor off the stream reports %+v", st)
	}

	// The stream ending ends Next.
	s.h.End(errors.New("gone"))
	if _, err := capt.Next(ctx); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("Next after the stream ended returned %v", err)
	}
}

func TestInputThroughSession(t *testing.T) {
	for _, c := range []struct {
		name    string
		logical bool
		scale   float64
		want    []any
	}{
		{"pixels", false, 0, []any{uint32(44), 640.0, 200.0}},
		{"logical by size", true, 0, []any{uint32(44), 320.0, 100.0}},
		{"logical by scale", true, 1.25, []any{uint32(44), 512.0, 160.0}},
	} {
		p := newFakePortal(t)
		p.size = []any{int32(640), int32(400)}
		d := p.desktop(filepath.Join(t.TempDir(), "token"))
		d.logicalInput = c.logical
		if c.scale > 0 {
			d.SetScale(func() float64 { return c.scale })
		}
		inj := d.Injector()
		// Input before a session goes nowhere.
		inj.Key(inject.KeyA, true)
		inj.Key(inject.KeyA, false)

		ctx, cancel := context.WithCancel(context.Background())
		go d.Capturer().Next(ctx)
		s := <-p.opened
		s.h.Frame(pipewire.Format{Format: pipewire.FormatBGRx, Width: 1280, Height: 800}, make([]byte, 1280*800*4), 1280*4)

		inj.Pointer(640, 200, server.ButtonLeft)
		inj.Key(inject.KeyLeftShift, true)
		inj.Wheel(0, -120)
		inj.Text("é")
		eventually(t, "the input", func() bool { return len(p.called("NotifyKeyboardKeysym")) == 2 })
		abs := p.called("NotifyPointerMotionAbsolute")
		if len(abs) != 1 || !slices.Equal(abs[0].Body[2:], c.want) {
			t.Errorf("%s moved the pointer with %v, want %v", c.name, abs, c.want)
		}
		if b := p.called("NotifyPointerButton"); len(b) != 1 || b[0].Body[2] != int32(0x110) || b[0].Body[3] != uint32(1) {
			t.Errorf("buttons %v", b)
		}
		if a := p.called("NotifyPointerAxisDiscrete"); len(a) != 1 || a[0].Body[2] != uint32(0) || a[0].Body[3] != int32(1) {
			t.Errorf("wheel %v", a)
		}

		// Ending the server session lets go of the button and key before
		// closing the portal's session.
		cancel()
		<-s.closed
		eventually(t, "the session to close", func() bool { return len(p.called("Close")) == 1 })
		calls := p.members()
		tail := calls[len(calls)-3:]
		if !slices.Equal(tail, []string{"NotifyPointerButton", "NotifyKeyboardKeycode", "Close"}) {
			t.Errorf("the session ended with %v", calls)
		}
		if k := p.called("NotifyKeyboardKeycode"); len(k) != 2 || k[1].Body[2] != int32(42) || k[1].Body[3] != uint32(0) {
			t.Errorf("keys %v", k)
		}
	}
}

func TestDeclinedAndClosed(t *testing.T) {
	p := newFakePortal(t)
	p.response = 1
	d := p.desktop(filepath.Join(t.TempDir(), "token"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := d.Capturer().Next(ctx); !errors.Is(err, ErrDeclined) {
		t.Fatalf("a declined session returned %v", err)
	}
	if len(p.called("OpenPipeWireRemote")) != 0 {
		t.Error("a declined session opened PipeWire")
	}
	eventually(t, "the declined session to close", func() bool { return len(p.called("Close")) == 1 })

	// The desktop closing the session ends it.
	p.response = 0
	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	errs := make(chan error, 1)
	go func() {
		_, err := d.Capturer().Next(sctx)
		errs <- err
	}()
	<-p.opened
	p.mu.Lock()
	bus := p.buses[len(p.buses)-1]
	p.mu.Unlock()
	starts := p.called("Start")
	handle := starts[len(starts)-1].Body[0].(dbus.ObjectPath)
	bus.Emit(handle, sessionIface, "Closed", "a{sv}", map[string]any{})
	if err := <-errs; err == nil || !strings.Contains(err.Error(), "closed the session") {
		t.Errorf("Next after the desktop closed the session returned %v", err)
	}
}

// leaving returns a fake portal and its desktop, which offers EIS, for a
// client that leaves while its session opens.
func leaving(t *testing.T) (*fakePortal, *Desktop) {
	p := newFakePortal(t)
	p.held, p.answer = make(chan struct{}, 1), make(chan struct{})
	d := p.desktop(filepath.Join(t.TempDir(), "token"))
	d.canEIS = func() bool { return true }
	d.openEIS = func(_ context.Context, fd int, _ string) (eisInput, error) {
		os.NewFile(uintptr(fd), "eis").Close()
		return &fakeEIS{}, nil
	}
	return p, d
}

// checkLeft checks that the first client's session made no call after the
// last one but to close what it opened, and that the next client gets one.
func (p *fakePortal) checkLeft(t *testing.T, d *Desktop, last string) {
	t.Helper()
	p.mu.Lock()
	conn := p.conns[1]
	p.mu.Unlock()
	select {
	case <-conn.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the session left its connection open")
	}
	if last != "CreateSession" {
		eventually(t, "the session to close", func() bool {
			return slices.ContainsFunc(p.called("Close"), func(m *dbus.Message) bool { return m.Interface == sessionIface })
		})
	}
	calls := p.members()
	i := slices.Index(calls, last)
	for _, m := range calls[i+1:] {
		if m != "Close" {
			t.Errorf("called %v after the client left at %s", calls[i+1:], last)
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := d.acquire(ctx); err != nil {
		t.Errorf("the next client's session: %v", err)
	}
}

func TestClientLeavesDuringCall(t *testing.T) {
	for _, member := range []string{"CreateSession", "SelectDevices", "SelectSources", "RequestClipboard", "Start", "ConnectToEIS", "OpenPipeWireRemote"} {
		t.Run(member, func(t *testing.T) {
			p, d := leaving(t)
			p.hold = member
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			left := make(chan error, 1)
			go func() {
				_, err := d.Capturer().Next(ctx)
				left <- err
			}()
			<-p.held
			cancel()
			// Nothing reaches the portal before it has answered the call.
			time.Sleep(50 * time.Millisecond)
			if calls := p.members(); calls[len(calls)-1] != member {
				t.Errorf("called %v while the portal handled %s", calls, member)
			}
			select {
			case <-p.conns[1].Done():
				t.Errorf("closed the connection while the portal handled %s", member)
			default:
			}
			close(p.answer)
			if err := <-left; !errors.Is(err, context.Canceled) {
				t.Errorf("Next returned %v", err)
			}
			p.checkLeft(t, d, member)
		})
	}
}

func TestClientLeavesBeforeResponse(t *testing.T) {
	for _, member := range []string{"CreateSession", "SelectDevices", "SelectSources", "Start"} {
		t.Run(member, func(t *testing.T) {
			p, d := leaving(t)
			p.silent = member
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			left := make(chan error, 1)
			go func() {
				_, err := d.Capturer().Next(ctx)
				left <- err
			}()
			<-p.held
			// The bus answers in order, so the call's answer has come too.
			p.conns[1].Property(ctx, busName, objectPath, remoteDesktop, "version")
			time.Sleep(50 * time.Millisecond)
			cancel()
			if err := <-left; !errors.Is(err, context.Canceled) {
				t.Errorf("Next returned %v", err)
			}
			if closed := p.called("Close"); len(closed) == 0 || closed[0].Interface != requestIface {
				t.Errorf("closed %v, want the request first", closed)
			}
			p.checkLeft(t, d, member)
		})
	}
}

func TestClientLeavesWaitingForInput(t *testing.T) {
	p, d := leaving(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := d.openEIS
	d.openEIS = func(ctx context.Context, fd int, id string) (eisInput, error) {
		eis, _ := open(ctx, fd, id)
		cancel()
		d.openEIS = open
		return eis, nil
	}
	if _, err := d.Capturer().Next(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Next returned %v", err)
	}
	p.checkLeft(t, d, "ConnectToEIS")
}

// TestClientLeavesDuringLateInput has the client leave while the session's
// first input still connects EIS.
func TestClientLeavesDuringLateInput(t *testing.T) {
	p, d := leaving(t)
	d.inputUnused.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := d.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.hold = "ConnectToEIS"
	p.mu.Unlock()
	go d.PointerMotion(1, 1)
	<-p.held
	cancel()
	time.Sleep(50 * time.Millisecond)
	if n := len(p.called("Close")); n != 0 {
		t.Errorf("closed the session before the portal answered")
	}
	close(p.answer)
	// The input went to the portal itself, before the session closed.
	p.checkLeft(t, d, "NotifyPointerMotion")
}

// TestClientLeavesSlowPortal has a portal take longer to answer than a
// client that left waits: the session closes only once it answered.
func TestClientLeavesSlowPortal(t *testing.T) {
	p, d := leaving(t)
	d.answerWait = 20 * time.Millisecond
	p.hold = "OpenPipeWireRemote"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	left := make(chan error, 1)
	go func() {
		_, err := d.Capturer().Next(ctx)
		left <- err
	}()
	<-p.held
	cancel()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Errorf("Next returned %v", err)
	}
	if n := len(p.called("Close")); n != 0 {
		t.Errorf("closed the session before the portal answered")
	}
	close(p.answer)
	p.checkLeft(t, d, "OpenPipeWireRemote")
}

func TestLogicalInputDetection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		env         string
		owners      map[string]bool
		wantLogical bool
	}{
		{
			name:        "explicit GNOME env",
			env:         "ubuntu:GNOME",
			wantLogical: false,
		},
		{
			name:        "explicit KDE env overrides D-Bus",
			env:         "KDE",
			owners:      map[string]bool{"org.gnome.Mutter.DisplayConfig": true},
			wantLogical: true,
		},
		{
			name:        "empty env with Mutter D-Bus owner",
			env:         "",
			owners:      map[string]bool{"org.gnome.Mutter.DisplayConfig": true},
			wantLogical: false,
		},
		{
			name:        "empty env with GNOME Shell D-Bus owner",
			env:         "",
			owners:      map[string]bool{"org.gnome.Shell": true},
			wantLogical: false,
		},
		{
			name:        "empty env without GNOME D-Bus owner",
			env:         "",
			owners:      map[string]bool{"org.kde.KWin": true},
			wantLogical: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CURRENT_DESKTOP", tc.env)
			p := newFakePortal(t)
			p.owners = tc.owners
			d := p.desktop(filepath.Join(t.TempDir(), "token"))
			if d.logicalInput != tc.wantLogical {
				t.Fatalf("logicalInput = %v, want %v", d.logicalInput, tc.wantLogical)
			}
		})
	}
}

type fakeEIS struct {
	mu        sync.Mutex
	mappingID string
	calls     []string
	closed    bool
}

func (f *fakeEIS) add(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeEIS) PointerMotionAbsolute(x, y float64, fw, fh int) {
	f.add("abs " + strings.TrimSpace(strings.Join([]string{itoa(int(x)), itoa(int(y)), itoa(fw), itoa(fh)}, ",")))
}
func (f *fakeEIS) PointerMotion(dx, dy float64)  { f.add("rel " + itoa(int(dx)) + "," + itoa(int(dy))) }
func (f *fakeEIS) PointerButton(b int32, p bool) { f.add("btn " + itoa(int(b)) + "," + boolStr(p)) }
func (f *fakeEIS) PointerAxisDiscrete(a uint32, s int32) {
	f.add("axis " + itoa(int(a)) + "," + itoa(int(s)))
}
func (f *fakeEIS) KeyboardKeycode(c int32, p bool) { f.add("key " + itoa(int(c)) + "," + boolStr(p)) }
func (f *fakeEIS) KeyboardKeysym(s int32, p bool)  { f.add("sym " + itoa(int(s)) + "," + boolStr(p)) }
func (f *fakeEIS) HasKeysym(s int32) bool          { return s < 0x7F || s >= 0xff00 && s <= 0xffff }
func (f *fakeEIS) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func boolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func TestPortalSkipsUnchangedFrames(t *testing.T) {
	p := newFakePortal(t)
	d := p.desktop(filepath.Join(t.TempDir(), "token"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	frames := make(chan server.Frame, 8)
	go func() {
		for {
			f, err := d.Capturer().Next(ctx)
			if err != nil {
				return
			}
			frames <- f
		}
	}()
	cursors := make(chan server.CursorState, 8)
	go func() {
		for {
			c, err := d.Cursor().Next(ctx)
			if err != nil {
				return
			}
			cursors <- c
		}
	}()

	st := <-p.opened
	fmtBGRx := pipewire.Format{Format: pipewire.FormatBGRx, Width: 4, Height: 2}
	// Stride padded to 24 bytes (> 4*4=16) to test row-wise comparison.
	stride := 24
	buf1 := make([]byte, stride*2)
	buf1[0], buf1[4], buf1[stride+0] = 10, 20, 30

	// First frame always arrives.
	st.h.Cursor(pipewire.Cursor{Visible: true, X: 1, Y: 2})
	st.h.Frame(fmtBGRx, buf1, stride)
	f1 := <-frames
	f1.(*capture.Frame).Done()
	c1 := <-cursors
	if c1.X != 1 || c1.Y != 2 {
		t.Fatalf("first cursor = (%d,%d), want (1,2)", c1.X, c1.Y)
	}

	// Second buffer with identical visible pixels (even if stride padding bytes differ):
	// video frame is skipped, while cursor update still arrives immediately.
	bufDup := append([]byte(nil), buf1...)
	bufDup[16] = 99 // padding byte outside row=16
	st.h.Cursor(pipewire.Cursor{Visible: true, X: 3, Y: 1})
	st.h.Frame(fmtBGRx, bufDup, stride)
	c2 := <-cursors
	if c2.X != 3 || c2.Y != 1 {
		t.Fatalf("second cursor = (%d,%d), want (3,1)", c2.X, c2.Y)
	}
	select {
	case unexpected := <-frames:
		unexpected.(*capture.Frame).Done()
		t.Fatal("duplicate frame was emitted instead of skipped")
	case <-time.After(40 * time.Millisecond):
	}

	// Changing a single visible pixel delivers a new frame immediately.
	bufChanged := append([]byte(nil), buf1...)
	bufChanged[stride+15] = 77
	st.h.Frame(fmtBGRx, bufChanged, stride)
	select {
	case f2 := <-frames:
		f2.(*capture.Frame).Done()
	case <-time.After(time.Second):
		t.Fatal("changed frame was not delivered")
	}

	// Dimension change delivers a new frame even with zeroed bytes.
	fmtSmall := pipewire.Format{Format: pipewire.FormatBGRx, Width: 2, Height: 2}
	st.h.Frame(fmtSmall, make([]byte, 2*4*2), 8)
	select {
	case f3 := <-frames:
		w, h := f3.Size()
		f3.(*capture.Frame).Done()
		if w != 2 || h != 2 {
			t.Fatalf("resized frame = %dx%d, want 2x2", w, h)
		}
	case <-time.After(time.Second):
		t.Fatal("resized frame was not delivered")
	}
}

func TestPortalConnectToEISAndFallback(t *testing.T) {
	t.Run("uses_eis_when_available", func(t *testing.T) {
		p := newFakePortal(t)
		p.mappingID = "mon-1"
		d := p.desktop(filepath.Join(t.TempDir(), "token"))
		fe := &fakeEIS{}
		d.canEIS = func() bool { return true }
		d.openEIS = func(_ context.Context, fd int, mappingID string) (eisInput, error) {
			os.NewFile(uintptr(fd), "eis").Close()
			fe.mappingID = mappingID
			return fe, nil
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f, err := d.Capturer().Next(ctx)
			if err == nil {
				f.(*capture.Frame).Done()
			}
		}()
		st := <-p.opened
		st.h.Frame(pipewire.Format{Format: pipewire.FormatBGRx, Width: 640, Height: 480}, make([]byte, 640*480*4), 640*4)
		<-done

		if fe.mappingID != "mon-1" {
			t.Fatalf("EIS mapping_id = %q, want mon-1", fe.mappingID)
		}
		inj := d.Injector()
		inj.Pointer(100, 200, server.ButtonLeft)
		inj.(server.PointerDeltaInjector).PointerDelta(5, -3, server.ButtonLeft)
		inj.Wheel(0, 120)
		inj.Key(inject.KeyA, true)
		inj.Text("a")

		fe.mu.Lock()
		got := append([]string(nil), fe.calls...)
		fe.mu.Unlock()
		want := []string{
			"abs 100,200,640,480",
			"btn 272,true",
			"rel 5,-3",
			"axis 0,-1",
			"key 30,true",
			"sym 97,true",
			"sym 97,false",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("EIS calls:\n got %v\nwant %v", got, want)
		}
		for _, m := range []string{"NotifyPointerMotionAbsolute", "NotifyPointerMotion", "NotifyPointerButton", "NotifyPointerAxisDiscrete", "NotifyKeyboardKeycode", "NotifyKeyboardKeysym"} {
			if len(p.called(m)) != 0 {
				t.Errorf("unexpected D-Bus %s call while EIS active", m)
			}
		}

		cancel()
		eventually(t, "EIS to close", func() bool {
			fe.mu.Lock()
			defer fe.mu.Unlock()
			return fe.closed
		})
	})

	t.Run("falls_back_to_dbus_when_eis_fails", func(t *testing.T) {
		p := newFakePortal(t)
		p.eisErr = &dbus.Error{Name: "org.freedesktop.DBus.Error.NotSupported"}
		d := p.desktop(filepath.Join(t.TempDir(), "token"))
		d.canEIS = func() bool { return true }
		d.openEIS = func(_ context.Context, fd int, _ string) (eisInput, error) {
			t.Fatal("openEIS should not be called when ConnectToEIS errors")
			return nil, nil
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			f, err := d.Capturer().Next(ctx)
			if err == nil {
				f.(*capture.Frame).Done()
			}
		}()
		st := <-p.opened
		st.h.Frame(pipewire.Format{Format: pipewire.FormatBGRx, Width: 320, Height: 200}, make([]byte, 320*200*4), 320*4)
		eventually(t, "session ready", func() bool { return d.current() != nil })

		d.Injector().Pointer(10, 20, 0)
		if len(p.called("NotifyPointerMotionAbsolute")) != 1 {
			t.Fatalf("NotifyPointerMotionAbsolute calls = %d, want 1", len(p.called("NotifyPointerMotionAbsolute")))
		}
	})
}

func TestInputUnused(t *testing.T) {
	open := func(t *testing.T, unused bool) (*fakePortal, *Desktop, *fakeEIS) {
		p := newFakePortal(t)
		p.mappingID = "mon-1"
		d := p.desktop(filepath.Join(t.TempDir(), "token"))
		eis := &fakeEIS{}
		d.canEIS = func() bool { return true }
		d.openEIS = func(_ context.Context, fd int, mappingID string) (eisInput, error) {
			os.NewFile(uintptr(fd), "eis").Close()
			eis.mappingID = mappingID
			return eis, nil
		}
		d.Capturer().(*capturer).SetInputUnused(unused)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		if _, err := d.acquire(ctx); err != nil {
			t.Fatal(err)
		}
		return p, d, eis
	}

	t.Run("read-only host", func(t *testing.T) {
		p, _, _ := open(t, true)
		if n := len(p.called("ConnectToEIS")); n != 0 {
			t.Errorf("connected to EIS %d times", n)
		}
		// The user is asked for the same as ever, so a saved choice holds.
		if types := option(p.called("SelectDevices")[0], "types"); types != uint32(3) {
			t.Errorf("selected devices %v", types)
		}
	})

	t.Run("host with input", func(t *testing.T) {
		p, _, _ := open(t, false)
		calls := p.members()
		eis, pw := slices.Index(calls, "ConnectToEIS"), slices.Index(calls, "OpenPipeWireRemote")
		if eis < 0 || eis > pw {
			t.Errorf("called %v, want EIS connected as the session opens", calls)
		}
	})

	// The host stopped being read-only while the session went on.
	t.Run("input after all", func(t *testing.T) {
		p, d, eis := open(t, true)
		inj := d.Injector()
		inj.Key(inject.KeyA, true)
		inj.Key(inject.KeyA, false)
		if n := len(p.called("ConnectToEIS")); n != 1 || eis.mappingID != "mon-1" {
			t.Errorf("connected to EIS %d times, for %q", n, eis.mappingID)
		}
		if want := []string{"key 30,true", "key 30,false"}; !slices.Equal(eis.calls, want) {
			t.Errorf("EIS got %v, want %v", eis.calls, want)
		}
		if n := len(p.called("NotifyKeyboardKeycode")); n != 0 {
			t.Errorf("notified the portal of %d keys", n)
		}
	})
}

func TestPortalRecoversOnStreamLost(t *testing.T) {
	p := newFakePortal(t)
	d := p.desktop(filepath.Join(t.TempDir(), "token"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	frames := make(chan server.Frame, 4)
	errs := make(chan error, 1)
	go func() {
		for {
			f, err := d.Capturer().Next(ctx)
			if err != nil {
				errs <- err
				return
			}
			frames <- f
		}
	}()

	// Initial stream delivers 4x2 frame.
	st1 := <-p.opened
	st1.h.Frame(pipewire.Format{Format: pipewire.FormatBGRx, Width: 4, Height: 2}, make([]byte, 4*2*4), 16)
	f1 := <-frames
	w1, h1 := f1.Size()
	f1.(*capture.Frame).Done()
	if w1 != 4 || h1 != 2 {
		t.Fatalf("first frame = %dx%d, want 4x2", w1, h1)
	}

	// Simulate Mutter destroying its PipeWire node on mid-session mode switch.
	st1.h.End(pipewire.ErrStreamLost)

	// Portal transparently reopens a second stream using the saved restore token.
	st2 := <-p.opened
	st2.h.Frame(pipewire.Format{Format: pipewire.FormatBGRx, Width: 8, Height: 4}, make([]byte, 8*4*4), 32)
	select {
	case f2 := <-frames:
		w2, h2 := f2.Size()
		f2.(*capture.Frame).Done()
		if w2 != 8 || h2 != 4 {
			t.Fatalf("recovered frame = %dx%d, want 8x4", w2, h2)
		}
	case err := <-errs:
		t.Fatalf("Next failed instead of recovering: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for recovered frame")
	}

	if got := len(p.called("Start")); got != 2 {
		t.Fatalf("Start calls = %d, want 2", got)
	}
}

// A stream lost before it sends a picture, as when the monitor's mode changes
// between the portal's answer and the stream, is opened again, and one lost
// again and again ends the capture with why.
func TestStreamLostBeforePicture(t *testing.T) {
	defer func(p time.Duration) { restartPause = p }(restartPause)
	restartPause = time.Millisecond
	lost := fmt.Errorf("%w: no target node available", pipewire.ErrStreamLost)
	picture := func(s *fakeStream) {
		s.h.Frame(pipewire.Format{Format: pipewire.FormatBGRx, Width: 4, Height: 2}, make([]byte, 4*2*4), 16)
	}
	start := func(t *testing.T) (*fakePortal, *capturer, chan error) {
		p := newFakePortal(t)
		c := &capturer{d: p.desktop(filepath.Join(t.TempDir(), "token"))}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		results := make(chan error, 16)
		go func() {
			for {
				f, err := c.Next(ctx)
				if f != nil {
					f.(*capture.Frame).Done()
				}
				results <- err
				if err != nil {
					return
				}
			}
		}()
		return p, c, results
	}
	result := func(t *testing.T, results chan error) error {
		t.Helper()
		select {
		case err := <-results:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for a picture or an error")
			return nil
		}
	}

	t.Run("comes after all", func(t *testing.T) {
		p, _, results := start(t)
		for range maxRestarts {
			(<-p.opened).h.End(lost)
		}
		picture(<-p.opened)
		if err := result(t, results); err != nil {
			t.Error(err)
		}
	})
	t.Run("never comes", func(t *testing.T) {
		p, _, results := start(t)
		for range maxRestarts + 1 {
			(<-p.opened).h.End(lost)
		}
		err := result(t, results)
		if !errors.Is(err, pipewire.ErrStreamLost) || !strings.Contains(err.Error(), "no target node") {
			t.Errorf("the capture ended with %v, want why the streams were lost", err)
		}
		if n := len(p.called("Start")); n != maxRestarts+1 {
			t.Errorf("started %d sessions", n)
		}
	})
	t.Run("mode changes for ever", func(t *testing.T) {
		p, _, results := start(t)
		for range 2 * maxRestarts {
			s := <-p.opened
			picture(s)
			if err := result(t, results); err != nil {
				t.Fatal(err)
			}
			s.h.End(lost)
		}
	})
	t.Run("the user ends the sharing", func(t *testing.T) {
		p, _, results := start(t)
		(<-p.opened).h.End(errors.New("portal: the desktop closed the session"))
		if err := result(t, results); err == nil || len(p.called("Start")) != 1 {
			t.Errorf("shared again after %v", err)
		}
	})
}

// A portal that takes a call and leaves it unanswered ends the capture with an
// error, except as it waits for the user.
func TestPortalDoesNotAnswer(t *testing.T) {
	for _, member := range []string{"CreateSession", "SelectSources", "OpenPipeWireRemote"} {
		t.Run(member, func(t *testing.T) {
			p, d := leaving(t)
			d.answerWait = 20 * time.Millisecond
			if member == "OpenPipeWireRemote" {
				d.openWait = 50 * time.Millisecond
			} else {
				d.callWait = 200 * time.Millisecond
			}
			p.hold = member
			defer close(p.answer)
			failed := make(chan error, 1)
			go func() {
				_, err := (&capturer{d: d}).Next(t.Context())
				failed <- err
			}()
			select {
			case err := <-failed:
				if !errors.Is(err, errNoAnswer) {
					t.Errorf("the capture ended with %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the capture still waits for the portal")
			}
		})
	}
	t.Run("the user thinks", func(t *testing.T) {
		p, d := leaving(t)
		d.callWait = 100 * time.Millisecond
		p.silent = "Start"
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		if _, err := (&capturer{d: d}).Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the capture gave up on the user: %v", err)
		}
	})
}
