//go:build unix

package portal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/oneo-me/nsgo-remote/internal/capture"
	"github.com/oneo-me/nsgo-remote/internal/dbus"
	"github.com/oneo-me/nsgo-remote/internal/dbus/dbustest"
	"github.com/oneo-me/nsgo-remote/internal/inject"
	"github.com/oneo-me/nsgo-remote/internal/pipewire"
	"github.com/oneo-me/nsgo-remote/server"
)

// fakePortal answers a desktop portal's methods on a fake bus per
// connection, and receives streams without PipeWire.
type fakePortal struct {
	t *testing.T

	mu sync.Mutex
	// response is the Start request's response code; tokens are the
	// restore tokens Start hands out in turn.
	response uint32
	tokens   []string
	calls    []*dbus.Message
	buses    []*dbustest.Bus
	streams  []*fakeStream
	opened   chan *fakeStream
	size     []any

	owners           map[string]bool
	clipboardVersion uint32
	clipboardEnabled bool
	requestClipErr   error
	selData          map[string][]byte
	selReadHook      func(mime string) (int, error)
	writeDone        chan writeDoneEvent
	transfers        map[uint32][]byte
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

func (p *fakePortal) record(m *dbus.Message) {
	p.mu.Lock()
	p.calls = append(p.calls, m)
	p.mu.Unlock()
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
	p.buses = append(p.buses, bus)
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
		bus.Emit(path, requestIface, "Response", "ua{sv}", code, results)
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
		p.mu.Unlock()
		streamProps := map[string]any{"source_type": dbus.MakeVariant(uint32(1))}
		if size != nil {
			streamProps["size"] = dbus.Variant{Sig: "(ii)", Value: size}
		}
		results := map[string]any{
			"devices":       dbus.MakeVariant(uint32(3)),
			"restore_token": dbus.MakeVariant(tok),
			"streams": dbus.Variant{Sig: "a(ua{sv})", Value: []any{
				[]any{uint32(44), streamProps},
			}},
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
