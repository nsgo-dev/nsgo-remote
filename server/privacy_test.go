package server_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// privacyScreen is a cover whose tests decide whether it goes up.
type privacyScreen struct {
	fail  error
	calls chan string
	ended func(error)
}

func (p *privacyScreen) Show(_ context.Context, ended func(error)) error {
	if p.fail != nil {
		return p.fail
	}
	p.ended = ended
	p.calls <- "show"
	return nil
}

func (p *privacyScreen) Hide() { p.calls <- "hide" }

// privately connects a client to a server with screen, and returns what the
// client hears.
func privately(t *testing.T, screen server.PrivacyScreen, set func(*server.Config, *client.Config)) (*fixture, *client.Session, chan client.Privacy) {
	t.Helper()
	f := newFixture()
	heard := make(chan client.Privacy, 8)
	sc := server.Config{Capturer: f.capture, Encoders: f.encoders, Injector: f.injector, Display: f.display, PrivacyScreen: screen}
	cc := client.Config{
		Decoders: f.decoders, Presenter: f.present, Width: 1280, Height: 800, Scale: 2,
		OnPrivacy: func(p client.Privacy) { heard <- p },
	}
	if set != nil {
		set(&sc, &cc)
	}
	f.server = server.New(sc)
	s, err := client.Connect(f.serve(), cc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return f, s, heard
}

func ask(t *testing.T, s *client.Session, on bool) {
	t.Helper()
	if err := s.SetPrivacyScreen(on); err != nil {
		t.Fatal(err)
	}
}

func hears(t *testing.T, heard chan client.Privacy, want client.Privacy) {
	t.Helper()
	if got := receive(t, heard); got != want {
		t.Errorf("the client heard %+v, want %+v", got, want)
	}
}

func calls(t *testing.T, p *privacyScreen, want string) {
	t.Helper()
	if got := receive(t, p.calls); got != want {
		t.Errorf("the screen was asked to %s, want %s", got, want)
	}
}

func TestPrivacyScreen(t *testing.T) {
	p := &privacyScreen{calls: make(chan string, 8)}
	f, s, heard := privately(t, p, nil)
	ask(t, s, true)
	calls(t, p, "show")
	hears(t, heard, client.Privacy{State: client.PrivacyOn})
	ask(t, s, true) // as is
	hears(t, heard, client.Privacy{State: client.PrivacyOn})
	ask(t, s, false)
	calls(t, p, "hide")
	hears(t, heard, client.Privacy{State: client.PrivacyOff})

	// Lifted at the computer, it stays so until asked for again.
	ask(t, s, true)
	calls(t, p, "show")
	hears(t, heard, client.Privacy{State: client.PrivacyOn})
	p.ended(nil)
	hears(t, heard, client.Privacy{State: client.PrivacyLifted})
	ask(t, s, true)
	calls(t, p, "show")
	hears(t, heard, client.Privacy{State: client.PrivacyOn})
	p.ended(errors.New("a display shows it"))
	hears(t, heard, client.Privacy{State: client.PrivacyUnavailable, Reason: "a display shows it"})
	ask(t, s, false)
	hears(t, heard, client.Privacy{State: client.PrivacyOff})

	// It goes with the session.
	ask(t, s, true)
	calls(t, p, "show")
	s.Close()
	f.ended(t)
	select {
	case got := <-p.calls:
		if got != "hide" {
			t.Errorf("the session's end asked the screen to %s", got)
		}
	default:
		t.Error("the session ended with the displays covered")
	}
}

func TestPrivacyScreenAfterBrokenStream(t *testing.T) {
	p := &privacyScreen{calls: make(chan string, 8)}
	f := newFixture()
	f.server = server.New(server.Config{Capturer: f.capture, Encoders: f.encoders, Injector: f.injector, Display: f.display, PrivacyScreen: p})
	stream := f.serve()
	s := f.connect(t, stream)
	ask(t, s, true)
	calls(t, p, "show")
	stream.Close()
	calls(t, p, "hide")
	f.ended(t)
}

func TestPrivacyScreenNotAvailable(t *testing.T) {
	t.Run("without one", func(t *testing.T) {
		_, s, heard := privately(t, nil, nil)
		if !s.CanPrivacyScreen() {
			t.Fatal("the server does not take the request")
		}
		ask(t, s, true)
		hears(t, heard, client.Privacy{State: client.PrivacyUnavailable})
	})
	t.Run("failed", func(t *testing.T) {
		p := &privacyScreen{fail: errors.New("captures show it"), calls: make(chan string, 8)}
		_, s, heard := privately(t, p, nil)
		ask(t, s, true)
		hears(t, heard, client.Privacy{State: client.PrivacyUnavailable, Reason: "captures show it"})
		ask(t, s, false)
		hears(t, heard, client.Privacy{State: client.PrivacyOff})
	})
	t.Run("read-only client", func(t *testing.T) {
		p := &privacyScreen{calls: make(chan string, 8)}
		_, s, heard := privately(t, p, func(_ *server.Config, c *client.Config) { c.ReadOnly = true })
		ask(t, s, true) // the server only learns that the client is read-only with its hello
		hears(t, heard, client.Privacy{State: client.PrivacyUnavailable})
	})
	t.Run("read-only server", func(t *testing.T) {
		_, s, _ := privately(t, nil, func(c *server.Config, _ *client.Config) { c.ReadOnly = true })
		if err := s.SetPrivacyScreen(true); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("asking a read-only server: %v", err)
		}
	})
}
