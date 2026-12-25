package host

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/server"
)

func TestHostMultiSessionStateAndEndByID(t *testing.T) {
	d, journal := setup(t)
	h := &Host{
		Platform:    fakePlatform(d),
		MaxSessions: 3,
	}
	if err := h.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Stop)

	// 1st session: interactive controller.
	c1 := connect(t, dial(t, h))
	followed(t, d, journal)

	// 2nd session: read-only viewer joins immediately without waiting.
	startAt := time.Now()
	c2, err := client.Connect(dial(t, h), client.Config{
		Decoders: decoders{}, Presenter: presenter{}, ReadOnly: true,
	})
	if err != nil {
		t.Fatalf("read-only viewer 2: %v", err)
	}
	if elapsed := time.Since(startAt); elapsed > 500*time.Millisecond {
		t.Errorf("concurrent read-only viewer waited %v, want immediate admission", elapsed)
	}
	defer c2.Close()

	// 3rd session: another read-only viewer joins.
	c3, err := client.Connect(dial(t, h), client.Config{
		Decoders: decoders{}, Presenter: presenter{}, ReadOnly: true,
	})
	if err != nil {
		t.Fatalf("read-only viewer 3: %v", err)
	}
	defer c3.Close()

	// 4th session: refused because MaxSessions == 3.
	_, err = client.Connect(dial(t, h), client.Config{
		Decoders: decoders{}, Presenter: presenter{}, ReadOnly: true,
	})
	var closed *client.ClosedError
	if !errors.As(err, &closed) || closed.Reason != server.ErrBusy.Error() {
		t.Fatalf("4th client error = %v, want ClosedError(ErrBusy)", err)
	}

	// Verify Sessions() and comparable State() (Session + SessionCount).
	waitFor(t, "3 sessions in State", func() bool { return h.State().SessionCount == 3 })
	st := h.State()
	if st != h.State() {
		t.Errorf("State comparison failed")
	}
	sessions := h.Sessions()
	if len(sessions) != 3 {
		t.Fatalf("len(Sessions()) = %d, want 3", len(sessions))
	}
	if st.Session != sessions[0].Address || st.Session == "" {
		t.Errorf("State().Session = %q, Sessions()[0].Address = %q", st.Session, sessions[0].Address)
	}
	if sessions[0].ReadOnly || !sessions[1].ReadOnly || !sessions[2].ReadOnly {
		t.Errorf("ReadOnly flags = [%v, %v, %v], want [false, true, true]",
			sessions[0].ReadOnly, sessions[1].ReadOnly, sessions[2].ReadOnly)
	}
	if sessions[0].ID == "" || sessions[0].ID == sessions[1].ID || sessions[1].ID == sessions[2].ID {
		t.Errorf("session IDs not unique: %+v", sessions)
	}

	// EndSessionByID ends ONLY viewer 2; controller and viewer 3 stay connected.
	h.EndSessionByID(sessions[1].ID)
	select {
	case <-c2.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("viewer 2 did not end after EndSessionByID")
	}
	waitFor(t, "2 sessions remaining", func() bool { return h.State().SessionCount == 2 && len(h.Sessions()) == 2 })
	select {
	case <-c1.Done():
		t.Fatal("controller ended when EndSessionByID targeted viewer 2")
	case <-c3.Done():
		t.Fatal("viewer 3 ended when EndSessionByID targeted viewer 2")
	default:
	}

	// EndSession ends all remaining sessions and restores display.
	h.EndSession()
	select {
	case <-c1.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("controller did not end after EndSession")
	}
	select {
	case <-c3.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("viewer 3 did not end after EndSession")
	}
	idle(t, h)
	restored(t, d, journal)
}

func TestHostSettingsUpdateAcrossRestart(t *testing.T) {
	d, _ := setup(t)
	var platformCalls atomic.Int32
	h := &Host{
		Platform: func() (server.Config, DisplayBackend, error) {
			platformCalls.Add(1)
			return server.Config{
				Capturer: capturer{},
				Encoders: encoders{},
				Injector: injector{},
			}, d, nil
		},
		MaxSessions: 1,
		ReadOnly:    false,
	}
	t.Cleanup(h.Stop)

	if err := h.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	c1 := connect(t, dial(t, h))
	if c1.ServerReadOnly() || !c1.CanControl() {
		t.Fatalf("initial session should be interactive: ServerReadOnly=%v CanControl=%v", c1.ServerReadOnly(), c1.CanControl())
	}
	c1.Close()
	idle(t, h)

	// Stop, update ReadOnly and MaxSessions, and Start again.
	h.Stop()
	h.ReadOnly = true
	h.MaxSessions = 3
	if err := h.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}

	r1, err := client.Connect(dial(t, h), client.Config{Decoders: decoders{}, Presenter: presenter{}})
	if err != nil {
		t.Fatalf("r1 connect after restart: %v", err)
	}
	defer r1.Close()
	if !r1.ServerReadOnly() || r1.CanControl() {
		t.Fatalf("r1 after ReadOnly=true: ServerReadOnly=%v CanControl=%v", r1.ServerReadOnly(), r1.CanControl())
	}
	r2, err := client.Connect(dial(t, h), client.Config{Decoders: decoders{}, Presenter: presenter{}})
	if err != nil {
		t.Fatalf("r2 concurrent connect after MaxSessions=3: %v", err)
	}
	defer r2.Close()

	// Stop, switch ReadOnly back off and NoFiles on, Start again.
	h.Stop()
	h.ReadOnly = false
	h.NoFiles = true
	h.MaxSessions = 1
	if err := h.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	c2 := connect(t, dial(t, h))
	defer c2.Close()
	if c2.ServerReadOnly() || !c2.CanControl() {
		t.Fatalf("c2 after ReadOnly=false: ServerReadOnly=%v CanControl=%v", c2.ServerReadOnly(), c2.CanControl())
	}
	if c2.CanSendFiles() {
		t.Error("c2.CanSendFiles() = true after NoFiles=true, want false")
	}
	if n := platformCalls.Load(); n != 1 {
		t.Errorf("Platform initialized %d times across Stop/Start restarts, want 1", n)
	}
}

// inputCapturer hears whether the host has a use for input.
type inputCapturer struct {
	capturer
	unused chan bool
}

func (c inputCapturer) SetInputUnused(unused bool) { c.unused <- unused }

// TestHostInputUnused checks that only the host's own ReadOnly, as it is when
// each session starts, leaves input unused, not a client's.
func TestHostInputUnused(t *testing.T) {
	d, _ := setup(t)
	c := inputCapturer{unused: make(chan bool, 4)}
	h := &Host{
		Platform: func() (server.Config, DisplayBackend, error) {
			return server.Config{Capturer: c, Encoders: encoders{}, Injector: injector{}}, d, nil
		},
		MaxSessions: 4,
	}
	t.Cleanup(h.Stop)
	for _, tt := range []struct{ host, client bool }{{true, false}, {false, true}, {false, false}} {
		h.ReadOnly = tt.host
		a, b := net.Pipe()
		go h.Serve(context.Background(), b, "viewer")
		s, err := client.Connect(a, client.Config{Decoders: decoders{}, Presenter: presenter{}, ReadOnly: tt.client})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if got := <-c.unused; got != tt.host {
			t.Errorf("host read-only %v, client %v: input unused %v", tt.host, tt.client, got)
		}
	}
}

func TestHostDisplaysAndSelectDisplay(t *testing.T) {
	d, _ := setupDesk(t)
	h := &Host{
		Platform:    deskPlatform(d),
		MaxSessions: 4,
		ReadOnly:    true,
	}
	t.Cleanup(h.Stop)

	list, err := h.Displays()
	if err != nil {
		t.Fatalf("Displays(): %v", err)
	}
	if len(list) != 2 || list[0].ID != "a" || list[1].ID != "b" {
		t.Fatalf("Displays() = %+v, want [a, b]", list)
	}

	cli1, srv1 := net.Pipe()
	done1 := make(chan error, 1)
	go func() { done1 <- h.Serve(context.Background(), srv1, "v1") }()
	s1, lists1 := connectDesk(t, cli1)
	defer s1.Close()

	cli2, srv2 := net.Pipe()
	done2 := make(chan error, 1)
	go func() { done2 <- h.Serve(context.Background(), srv2, "v2") }()
	s2, lists2 := connectDesk(t, cli2)
	defer s2.Close()

	if l := <-lists1; l.Shown != "a" {
		t.Fatalf("s1 initial shown = %q, want a", l.Shown)
	}
	if l := <-lists2; l.Shown != "a" {
		t.Fatalf("s2 initial shown = %q, want a", l.Shown)
	}

	if err := h.SelectDisplay("b"); err != nil {
		t.Fatalf("Host.SelectDisplay(b): %v", err)
	}
	if l := <-lists1; l.Shown != "b" {
		t.Fatalf("s1 shown after Host.SelectDisplay(b) = %q, want b", l.Shown)
	}
	if l := <-lists2; l.Shown != "b" {
		t.Fatalf("s2 shown after Host.SelectDisplay(b) = %q, want b", l.Shown)
	}

	s1.Close()
	s2.Close()
	<-done1
	<-done2
}
