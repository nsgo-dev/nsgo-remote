//go:build linux && !android

package audio

import (
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/pipewire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// source captures the default output's monitor through PipeWire, which
// GNOME, KDE and wlroots desktops run; X11 desktops too, where it serves
// their sound.
type source struct{}

// New returns the Linux sound capture.
func New() (server.AudioSource, error) { return source{}, nil }

type capture struct {
	*queue
	stream *pipewire.Stream
	once   sync.Once
}

// Open implements server.AudioSource.
func (source) Open() (server.AudioCapture, error) {
	c := &capture{queue: newQueue()}
	s, err := pipewire.OpenAudio(pipewire.AudioHandler{
		Samples: func(pcm []float32) {
			n := len(pcm) / pipewire.AudioChannels
			c.put(slices.Clone(pcm), time.Now().Add(-framesDuration(n, pipewire.AudioRate)))
		},
		// A daemon or output gone ends the capture; the session opens
		// another.
		End: c.fail,
	})
	if err != nil {
		return nil, err
	}
	c.stream = s
	return c, nil
}

// Close implements server.AudioCapture.
func (c *capture) Close() error {
	c.once.Do(func() {
		c.stream.Close()
		c.fail(errors.New("audio: the capture closed"))
	})
	return nil
}
