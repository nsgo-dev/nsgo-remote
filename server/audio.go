package server

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/wire"
)

// The sound's format, which every AudioCapture delivers and AudioEncoder
// takes: interleaved float32 samples from -1 to 1.
const (
	AudioSampleRate = wire.AudioSampleRate
	AudioChannels   = wire.AudioChannels
	// AudioFrame is the samples a channel each packet holds, 10 ms of
	// sound, short enough to keep the sound's latency near the picture's.
	AudioFrame = AudioSampleRate / 100
)

// AudioSource captures the sound the server's system plays.
type AudioSource interface {
	// Open starts capturing the sound of the system's default output.
	Open() (AudioCapture, error)
}

// AudioCapture is one capture of the system's sound.
type AudioCapture interface {
	// Read returns the next samples captured, in the sound's format, and
	// when the first of them was captured, waiting until some come, the
	// capture fails or ctx is done. A system playing nothing may send
	// none.
	Read(ctx context.Context) (pcm []float32, at time.Time, err error)
	Close() error
}

// AudioEncoder encodes the sound, a frame of AudioFrame samples a channel
// at a time, each into one packet.
type AudioEncoder interface {
	Encode(frame []float32) ([]byte, error)
	Close() error
}

// audioBitRate is the Opus encoder's bit rate: enough for music in libopus'
// low-delay mode, and little beside the picture.
const audioBitRate = 128000

// NewOpusEncoder opens NSGo Media's Opus encoder for the sound, which
// sessions use unless Config.AudioEncoder says otherwise.
func NewOpusEncoder() (AudioEncoder, error) {
	e, err := codec.NewAudioEncoder(codec.AudioEncoderConfig{
		Codec: codec.Opus, SampleRate: AudioSampleRate, Channels: AudioChannels,
		BitRate: audioBitRate, FrameDuration: 10 * time.Millisecond,
	})
	if err != nil {
		return nil, err
	}
	return opusEncoder{e}, nil
}

type opusEncoder struct{ e *codec.AudioEncoder }

func (o opusEncoder) Encode(frame []float32) ([]byte, error) {
	pkts, err := o.e.Encode(frame)
	if err != nil || len(pkts) == 0 {
		return nil, err
	}
	return pkts[0].Data, nil
}

func (o opusEncoder) Close() error { return o.e.Close() }

// audioRetry is how long a session waits, as a time.Duration, before it
// captures the sound again after the capture could not start or ended, as
// a changed output device ends it; tests shorten it.
var audioRetry atomic.Int64

func init() { audioRetry.Store(int64(2 * time.Second)) }

// sound captures, encodes and sends the system's sound until ctx is done.
// Sound is a comfort: when it cannot be captured or encoded, the session
// goes on without it.
func (s *session) sound(ctx context.Context) {
	open := s.cfg.AudioEncoder
	if open == nil {
		open = NewOpusEncoder
	}
	for {
		enc, err := open()
		if err != nil {
			return // no encoder now means none later
		}
		s.captureSound(ctx, enc)
		enc.Close()
		t := time.NewTimer(time.Duration(audioRetry.Load()))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// captureSound sends what one capture delivers until it fails or ctx is
// done.
func (s *session) captureSound(ctx context.Context, enc AudioEncoder) {
	c, err := s.cfg.Audio.Open()
	if err != nil {
		return
	}
	defer c.Close()
	var f audioFramer
	for {
		pcm, at, err := c.Read(ctx)
		if err != nil {
			return
		}
		failed := false
		f.add(pcm, at, func(frame []float32, at time.Time) {
			if failed {
				return
			}
			pkt, err := enc.Encode(frame)
			if err != nil {
				failed = true
				return
			}
			if len(pkt) > 0 {
				s.conn.SendAudio(&wire.Audio{Time: s.conn.Clock(at), Data: pkt})
			}
		})
		if failed {
			return
		}
	}
}

// audioJump is how far a capture's time may stray from the samples counted
// before the framer takes it as a gap and starts again from it.
const audioJump = 20 * time.Millisecond

// audioFramer cuts captured sound into frames of AudioFrame samples a
// channel and times each. It times a frame by the samples counted since
// the capture's times, which follows them slowly, so the frames keep to the
// server's clock however the capture's own clock drifts from it, without
// the jitter of each read's time.
type audioFramer struct {
	buf []float32
	// at is when buf's first sample was captured or, with buf empty, when
	// the next will be; started says it was set.
	at      time.Time
	started bool
}

// samplesDuration is how long n samples a channel play.
func samplesDuration(n int) time.Duration {
	return time.Duration(int64(n) * int64(time.Second) / AudioSampleRate)
}

// add takes pcm, captured from at, and calls emit with every whole frame
// it completes and its time. emit must not keep frame.
func (f *audioFramer) add(pcm []float32, at time.Time, emit func(frame []float32, at time.Time)) {
	if len(pcm) == 0 {
		return
	}
	if !f.started {
		f.at, f.started = at, true
	} else {
		expect := f.at.Add(samplesDuration(len(f.buf) / AudioChannels))
		off := at.Sub(expect)
		if off > audioJump || off < -audioJump {
			// A gap, such as the system playing nothing: the partial frame
			// before it goes, and the next starts at the capture's time.
			f.buf, f.at = f.buf[:0], at
		} else {
			f.at = f.at.Add(off / 16)
		}
	}
	f.buf = append(f.buf, pcm...)
	const n = AudioFrame * AudioChannels
	i := 0
	for ; len(f.buf)-i >= n; i += n {
		emit(f.buf[i:i+n], f.at)
		f.at = f.at.Add(samplesDuration(AudioFrame))
	}
	f.buf = f.buf[:copy(f.buf, f.buf[i:])]
}
