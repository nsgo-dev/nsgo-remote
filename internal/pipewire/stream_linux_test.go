//go:build linux && !android

package pipewire

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// video returns a stream as Open leaves it, without PipeWire: the test calls
// what PipeWire would.
func video(t *testing.T) (*Stream, chan error) {
	quit, connect, lost := pwMainLoopQuit, connectGrace, streamLostGrace
	pwMainLoopQuit = func(uintptr) int32 { return 0 }
	connectGrace, streamLostGrace = 300*time.Millisecond, 100*time.Millisecond
	ended := make(chan error, 4)
	s := &Stream{h: Handler{End: func(err error) { ended <- err }}}
	streamsMu.Lock()
	nextID++
	s.handle = nextID
	streams[s.handle] = s
	streamsMu.Unlock()
	t.Cleanup(func() {
		s.stopLostTimer()
		streamsMu.Lock()
		delete(streams, s.handle)
		pwMainLoopQuit, connectGrace, streamLostGrace = quit, connect, lost
		streamsMu.Unlock()
	})
	s.awaitStream(connectGrace, errNeverStarted)
	return s, ended
}

func (s *Stream) turn(state int32) {
	onStateChanged(s.handle, 0, uintptr(uint32(state)), nil)
}

func (s *Stream) fail(text string) {
	msg := append([]byte(text), 0)
	onStateChanged(s.handle, 0, uintptr(uint32(0xffffffff)), &msg[0])
}

func (s *Stream) clearFormat() { onParamChanged(s.handle, paramFormat, nil) }

func endsWithin(t *testing.T, ended chan error, least, most time.Duration) error {
	t.Helper()
	began := time.Now()
	select {
	case err := <-ended:
		if took := time.Since(began); took < least {
			t.Errorf("ended with %v after %v, want no sooner than %v", err, took, least)
		}
		if !errors.Is(err, ErrStreamLost) {
			t.Errorf("ended with %v, want the stream lost", err)
		}
		return err
	case <-time.After(most):
		t.Fatalf("goes on after %v", most)
		return nil
	}
}

func goesOn(t *testing.T, ended chan error, d time.Duration) {
	t.Helper()
	select {
	case err := <-ended:
		t.Fatalf("ended with %v", err)
	case <-time.After(d):
	}
}

func TestStreamLost(t *testing.T) {
	const soon = 2 * time.Second
	t.Run("nothing ever comes", func(t *testing.T) {
		_, ended := video(t)
		endsWithin(t, ended, 200*time.Millisecond, soon)
	})
	t.Run("the producer went before", func(t *testing.T) {
		s, ended := video(t)
		s.fail("no target node available")
		if err := endsWithin(t, ended, 0, 50*time.Millisecond); err != nil && !strings.Contains(err.Error(), "no target node") {
			t.Errorf("ended with %v, want PipeWire's reason", err)
		}
	})
	t.Run("the producer went before it streamed", func(t *testing.T) {
		s, ended := video(t)
		s.format = Format{Width: 4, Height: 2}
		s.clearFormat()
		endsWithin(t, ended, 50*time.Millisecond, soon)
	})
	t.Run("a still screen", func(t *testing.T) {
		s, ended := video(t)
		s.turn(stateStreaming) // and never a buffer
		goesOn(t, ended, 3*connectGrace)
	})
	t.Run("the producer goes", func(t *testing.T) {
		s, ended := video(t)
		s.format = Format{Width: 4, Height: 2}
		s.turn(stateStreaming)
		s.clearFormat()
		endsWithin(t, ended, 50*time.Millisecond, soon)
	})
	// The portal has a moment to say that the user ended the sharing.
	t.Run("it fails after it streamed", func(t *testing.T) {
		s, ended := video(t)
		s.turn(stateStreaming)
		s.fail("no target node available")
		endsWithin(t, ended, 50*time.Millisecond, soon)
	})
	t.Run("the producer comes back", func(t *testing.T) {
		s, ended := video(t)
		s.format = Format{Width: 4, Height: 2}
		s.turn(stateStreaming)
		s.clearFormat()
		s.turn(stateStreaming)
		goesOn(t, ended, 3*streamLostGrace)
	})
}

// Sound has a retry of its own, and hears of any failure at once.
func TestAudioStreamFails(t *testing.T) {
	s, ended := video(t)
	s.stopLostTimer()
	s.audio = &AudioHandler{}
	s.turn(stateStreaming)
	s.fail("gone")
	select {
	case err := <-ended:
		if errors.Is(err, ErrStreamLost) {
			t.Errorf("ended with %v", err)
		}
	case <-time.After(50 * time.Millisecond):
		t.Error("goes on")
	}
}
