package host

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// silentAudio is a sound capture that never starts.
type silentAudio struct{}

func (silentAudio) Open() (server.AudioCapture, error) { return nil, errors.New("no output") }

// TestNoAudio checks a host offers its system's sound, and NoAudio keeps it
// from clients.
func TestNoAudio(t *testing.T) {
	for _, noAudio := range []bool{false, true} {
		d, _ := setup(t)
		h := &Host{NoAudio: noAudio, Platform: func() (server.Config, DisplayBackend, error) {
			return server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: injector{}, Audio: silentAudio{}}, d, nil
		}}
		cli, srv := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- h.Serve(context.Background(), srv, "peer") }()
		s, err := client.Connect(cli, client.Config{Decoders: decoders{}, Presenter: presenter{}})
		if err != nil {
			t.Fatal(err)
		}
		if s.HasAudio() == noAudio {
			t.Errorf("with NoAudio %v the session has sound: %v", noAudio, s.HasAudio())
		}
		s.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the session did not end")
		}
		h.Stop()
	}
}
