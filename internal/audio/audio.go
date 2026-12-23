// Package audio captures the sound the server's system plays, one backend
// per system: ScreenCaptureKit on macOS, WASAPI loopback on Windows and the
// default sink's monitor through PipeWire on Linux. Each delivers it as
// server.AudioCapture's format, converting what the system gives.
package audio

import (
	"context"
	"errors"
	"sync"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// ErrUnsupported reports a system without a sound backend.
var ErrUnsupported = errors.New("audio: no capture of the system's sound on this system")

// maxChunks bounds the chunks waiting for a session to read; a session
// that falls further behind loses the oldest, as the sound is due now.
const maxChunks = 64

// chunk is captured sound and when its first frame was captured.
type chunk struct {
	pcm []float32
	at  time.Time
}

// queue hands what a system's callbacks capture to Read, never blocking
// them.
type queue struct {
	ch   chan chunk
	once sync.Once
	done chan struct{}
	err  error
}

func newQueue() *queue { return &queue{ch: make(chan chunk, maxChunks), done: make(chan struct{})} }

// put queues pcm, dropping the oldest chunk when the queue is full.
func (q *queue) put(pcm []float32, at time.Time) {
	if len(pcm) == 0 {
		return
	}
	for {
		select {
		case q.ch <- chunk{pcm, at}:
			return
		default:
		}
		select {
		case <-q.ch:
		default:
		}
	}
}

// fail ends the capture with err once.
func (q *queue) fail(err error) {
	q.once.Do(func() {
		q.err = err
		close(q.done)
	})
}

// Read implements server.AudioCapture.
func (q *queue) Read(ctx context.Context) ([]float32, time.Time, error) {
	select {
	case c := <-q.ch:
		return c.pcm, c.at, nil
	default:
	}
	select {
	case c := <-q.ch:
		return c.pcm, c.at, nil
	case <-q.done:
		return nil, time.Time{}, q.err
	case <-ctx.Done():
		return nil, time.Time{}, ctx.Err()
	}
}

// converter turns frames of a system's channels and rate into the sound's
// format: stereo at 48 kHz.
type converter struct {
	channels, rate int
	// format is how read finds the samples of interleaved frames.
	format sampleFormat
	// The rate's interpolation: the last frame of the previous call and
	// where the next frame out falls after it, in frames in.
	last    [2]float32
	pos     float64
	started bool
}

// sample reads channel c of frame i of interleaved or planar samples.
type sample func(i, c int) float32

// sampleFormat is how a system lays a sample out.
type sampleFormat int

const (
	sampleFloat32 sampleFormat = iota
	sampleInt16
	sampleInt32
)

// read returns the reader of n interleaved frames at data in the
// converter's channels and format.
func (v *converter) read(data unsafe.Pointer, n int) sample {
	ch := v.channels
	switch v.format {
	case sampleInt16:
		s := unsafe.Slice((*int16)(data), n*ch)
		return func(i, c int) float32 { return float32(s[i*ch+c]) / (1 << 15) }
	case sampleInt32:
		s := unsafe.Slice((*int32)(data), n*ch)
		return func(i, c int) float32 { return float32(s[i*ch+c]) / (1 << 31) }
	}
	s := unsafe.Slice((*float32)(data), n*ch)
	return func(i, c int) float32 { return s[i*ch+c] }
}

// convert appends to dst n frames read through at, in the converter's
// channels and rate, as the sound's format.
func (v *converter) convert(dst []float32, n int, at sample) []float32 {
	stereo := func(i int) (float32, float32) {
		switch v.channels {
		case 1:
			s := at(i, 0)
			return s, s
		case 2:
			return at(i, 0), at(i, 1)
		}
		// WAVE's order: front left and right, center, low frequency, then
		// pairs of left and right. The center and the pairs mix in at
		// -3 dB; the low frequency goes, as stereo speakers have none.
		const half = 0.70710678
		l, r := at(i, 0), at(i, 1)
		c := at(i, 2) * half
		l, r = l+c, r+c
		for k := 4; k+1 < v.channels; k += 2 {
			l += at(i, k) * half
			r += at(i, k+1) * half
		}
		return l, r
	}
	if v.rate == server.AudioSampleRate {
		for i := range n {
			l, r := stereo(i)
			dst = append(dst, l, r)
		}
		return dst
	}
	if n == 0 {
		return dst
	}
	step := float64(v.rate) / server.AudioSampleRate
	if !v.started {
		v.last[0], v.last[1] = stereo(0)
		v.pos, v.started = 1, true
	}
	// Frame -1 is the last of the previous call, frame k the call's k.
	frame := func(k int) (float32, float32) {
		if k < 0 {
			return v.last[0], v.last[1]
		}
		return stereo(k)
	}
	for ; v.pos < float64(n); v.pos += step {
		k := int(v.pos)
		f := float32(v.pos - float64(k))
		l0, r0 := frame(k - 1)
		l1, r1 := frame(k)
		dst = append(dst, l0+(l1-l0)*f, r0+(r1-r0)*f)
	}
	v.pos -= float64(n)
	v.last[0], v.last[1] = stereo(n - 1)
	return dst
}

// framesDuration is how long n frames take at rate.
func framesDuration(n, rate int) time.Duration {
	return time.Duration(int64(n) * int64(time.Second) / int64(rate))
}
