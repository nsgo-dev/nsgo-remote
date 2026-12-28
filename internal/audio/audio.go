// Package audio captures the sound the server's system plays, one backend
// per system: ScreenCaptureKit on macOS, WASAPI loopback on Windows and the
// default sink's monitor through PipeWire on Linux. Each delivers it as
// server.AudioCapture's format, converting what the system gives.
package audio

import (
	"context"
	"errors"
	"slices"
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
		const scale = float32(1.0 / (1 << 15))
		return func(i, c int) float32 { return float32(s[i*ch+c]) * scale }
	case sampleInt32:
		s := unsafe.Slice((*int32)(data), n*ch)
		const scale = float32(1.0 / (1 << 31))
		return func(i, c int) float32 { return float32(s[i*ch+c]) * scale }
	}
	s := unsafe.Slice((*float32)(data), n*ch)
	return func(i, c int) float32 { return s[i*ch+c] }
}

const surroundHalf = float32(0.70710678)

// convertInterleaved appends to dst n interleaved frames from data in the
// converter's channels, format, and rate without per-sample closure calls.
func (v *converter) convertInterleaved(dst []float32, data unsafe.Pointer, n int) []float32 {
	if n <= 0 {
		return dst
	}
	ch := v.channels
	if v.rate == server.AudioSampleRate {
		base := len(dst)
		dst = slices.Grow(dst, n*2)[:base+n*2]
		out := dst[base:]
		_ = out[n*2-1]
		switch v.format {
		case sampleFloat32:
			s := unsafe.Slice((*float32)(data), n*ch)
			switch ch {
			case 2:
				copy(out, s)
			case 1:
				for i := range n {
					x := s[i]
					out[i*2], out[i*2+1] = x, x
				}
			default:
				for i := range n {
					off := i * ch
					l, r := s[off], s[off+1]
					c := s[off+2] * surroundHalf
					l, r = l+c, r+c
					for k := 4; k+1 < ch; k += 2 {
						l += s[off+k] * surroundHalf
						r += s[off+k+1] * surroundHalf
					}
					out[i*2], out[i*2+1] = l, r
				}
			}
		case sampleInt16:
			const scale = float32(1.0 / (1 << 15))
			s := unsafe.Slice((*int16)(data), n*ch)
			switch ch {
			case 2:
				total := n * 2
				_ = s[total-1]
				i := 0
				for ; i+4 <= total; i += 4 {
					out[i] = float32(s[i]) * scale
					out[i+1] = float32(s[i+1]) * scale
					out[i+2] = float32(s[i+2]) * scale
					out[i+3] = float32(s[i+3]) * scale
				}
				for ; i < total; i++ {
					out[i] = float32(s[i]) * scale
				}
			case 1:
				for i := range n {
					x := float32(s[i]) * scale
					out[i*2], out[i*2+1] = x, x
				}
			default:
				for i := range n {
					off := i * ch
					l, r := float32(s[off])*scale, float32(s[off+1])*scale
					c := float32(s[off+2]) * scale * surroundHalf
					l, r = l+c, r+c
					for k := 4; k+1 < ch; k += 2 {
						l += float32(s[off+k]) * scale * surroundHalf
						r += float32(s[off+k+1]) * scale * surroundHalf
					}
					out[i*2], out[i*2+1] = l, r
				}
			}
		case sampleInt32:
			const scale = float32(1.0 / (1 << 31))
			s := unsafe.Slice((*int32)(data), n*ch)
			switch ch {
			case 2:
				total := n * 2
				_ = s[total-1]
				i := 0
				for ; i+4 <= total; i += 4 {
					out[i] = float32(s[i]) * scale
					out[i+1] = float32(s[i+1]) * scale
					out[i+2] = float32(s[i+2]) * scale
					out[i+3] = float32(s[i+3]) * scale
				}
				for ; i < total; i++ {
					out[i] = float32(s[i]) * scale
				}
			case 1:
				for i := range n {
					x := float32(s[i]) * scale
					out[i*2], out[i*2+1] = x, x
				}
			default:
				for i := range n {
					off := i * ch
					l, r := float32(s[off])*scale, float32(s[off+1])*scale
					c := float32(s[off+2]) * scale * surroundHalf
					l, r = l+c, r+c
					for k := 4; k+1 < ch; k += 2 {
						l += float32(s[off+k]) * scale * surroundHalf
						r += float32(s[off+k+1]) * scale * surroundHalf
					}
					out[i*2], out[i*2+1] = l, r
				}
			}
		}
		return dst
	}
	if v.format == sampleFloat32 && ch == 2 {
		s := unsafe.Slice((*float32)(data), n*2)
		_ = s[n*2-1]
		step := float64(v.rate) / server.AudioSampleRate
		fn := float64(n)
		if !v.started {
			v.last[0], v.last[1] = s[0], s[1]
			v.pos, v.started = 1, true
		}
		pos := v.pos
		if pos < fn {
			est := int((fn-pos)/step) + 4
			dst = slices.Grow(dst, est*2)
			outLen, outCap := len(dst), cap(dst)
			out := dst[:outCap]
			s0L, s0R := s[0], s[1]
			lLast, rLast := v.last[0], v.last[1]
			for pos < 1 && pos < fn && outLen+2 <= outCap {
				f := float32(pos)
				out[outLen] = lLast + (s0L-lLast)*f
				out[outLen+1] = rLast + (s0R-rLast)*f
				outLen += 2
				pos += step
			}
			for pos < fn && outLen+2 <= outCap {
				k := int(pos)
				f := float32(pos - float64(k))
				o := k * 2
				l0, r0 := s[o-2], s[o-1]
				out[outLen] = l0 + (s[o]-l0)*f
				out[outLen+1] = r0 + (s[o+1]-r0)*f
				outLen += 2
				pos += step
			}
			dst = out[:outLen]
			for ; pos < fn; pos += step {
				k := int(pos)
				f := float32(pos - float64(k))
				var l0, r0 float32
				if k == 0 {
					l0, r0 = lLast, rLast
				} else {
					l0, r0 = s[(k-1)*2], s[(k-1)*2+1]
				}
				dst = append(dst, l0+(s[k*2]-l0)*f, r0+(s[k*2+1]-r0)*f)
			}
		}
		v.pos = pos - fn
		v.last[0], v.last[1] = s[(n-1)*2], s[(n-1)*2+1]
		return dst
	}
	return v.convert(dst, n, v.read(data, n))
}

// convertPlanarFloat32 appends to dst n non-interleaved float32 frames from
// planes in the converter's channels and rate without per-sample closure calls.
func (v *converter) convertPlanarFloat32(dst []float32, planes [][]float32, n int) []float32 {
	if n <= 0 {
		return dst
	}
	ch := v.channels
	if v.rate == server.AudioSampleRate {
		base := len(dst)
		dst = slices.Grow(dst, n*2)[:base+n*2]
		out := dst[base:]
		_ = out[n*2-1]
		switch ch {
		case 2:
			pl, pr := planes[0][:n], planes[1][:n]
			_ = pl[n-1]
			_ = pr[n-1]
			for i := range n {
				out[i*2], out[i*2+1] = pl[i], pr[i]
			}
		case 1:
			p0 := planes[0][:n]
			_ = p0[n-1]
			for i := range n {
				x := p0[i]
				out[i*2], out[i*2+1] = x, x
			}
		default:
			for i := range n {
				l, r := planes[0][i], planes[1][i]
				c := planes[2][i] * surroundHalf
				l, r = l+c, r+c
				for k := 4; k+1 < ch; k += 2 {
					l += planes[k][i] * surroundHalf
					r += planes[k+1][i] * surroundHalf
				}
				out[i*2], out[i*2+1] = l, r
			}
		}
		return dst
	}
	return v.convert(dst, n, func(i, c int) float32 { return planes[c][i] })
}

// convert appends to dst n frames read through at, in the converter's
// channels and rate, as the sound's format.
func (v *converter) convert(dst []float32, n int, at sample) []float32 {
	if n == 0 {
		return dst
	}
	ch := v.channels
	if v.rate == server.AudioSampleRate {
		base := len(dst)
		dst = slices.Grow(dst, n*2)[:base+n*2]
		out := dst[base:]
		_ = out[n*2-1]
		switch ch {
		case 2:
			for i := range n {
				out[i*2], out[i*2+1] = at(i, 0), at(i, 1)
			}
		case 1:
			for i := range n {
				s := at(i, 0)
				out[i*2], out[i*2+1] = s, s
			}
		default:
			for i := range n {
				l, r := at(i, 0), at(i, 1)
				c := at(i, 2) * surroundHalf
				l, r = l+c, r+c
				for k := 4; k+1 < ch; k += 2 {
					l += at(i, k) * surroundHalf
					r += at(i, k+1) * surroundHalf
				}
				out[i*2], out[i*2+1] = l, r
			}
		}
		return dst
	}
	stereo := func(i int) (float32, float32) {
		switch ch {
		case 1:
			s := at(i, 0)
			return s, s
		case 2:
			return at(i, 0), at(i, 1)
		}
		l, r := at(i, 0), at(i, 1)
		c := at(i, 2) * surroundHalf
		l, r = l+c, r+c
		for k := 4; k+1 < ch; k += 2 {
			l += at(i, k) * surroundHalf
			r += at(i, k+1) * surroundHalf
		}
		return l, r
	}
	step := float64(v.rate) / server.AudioSampleRate
	if !v.started {
		v.last[0], v.last[1] = stereo(0)
		v.pos, v.started = 1, true
	}
	if est := int((float64(n)-v.pos)/step) + 2; est > 0 {
		dst = slices.Grow(dst, est*2)
	}
	// Frame -1 is the last of the previous call, frame k the call's k.
	for ; v.pos < float64(n); v.pos += step {
		k := int(v.pos)
		f := float32(v.pos - float64(k))
		var l0, r0 float32
		if k == 0 {
			l0, r0 = v.last[0], v.last[1]
		} else {
			l0, r0 = stereo(k - 1)
		}
		l1, r1 := stereo(k)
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
