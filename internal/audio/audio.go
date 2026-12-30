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

const (
	int16Scale   = float32(1.0 / (1 << 15))
	int32Scale   = float32(1.0 / (1 << 31))
	surroundHalf = float32(0.70710678)
)

// readFloat32 returns the reader of interleaved float32 frames in the
// converter's channels.
func (v *converter) readFloat32(s []float32) sample {
	ch := v.channels
	return func(i, c int) float32 { return s[i*ch+c] }
}

// readInt16 returns the reader of interleaved int16 frames in the converter's
// channels.
func (v *converter) readInt16(s []int16) sample {
	ch := v.channels
	return func(i, c int) float32 { return float32(s[i*ch+c]) * int16Scale }
}

// readInt32 returns the reader of interleaved int32 frames in the converter's
// channels.
func (v *converter) readInt32(s []int32) sample {
	ch := v.channels
	return func(i, c int) float32 { return float32(s[i*ch+c]) * int32Scale }
}

// convertInterleavedFloat32 appends to dst n interleaved float32 frames from s
// in the converter's channels and rate without per-sample closure calls.
func (v *converter) convertInterleavedFloat32(dst, s []float32, n int) []float32 {
	if n <= 0 {
		return dst
	}
	ch := v.channels
	s = s[:n*ch]
	if v.rate == server.AudioSampleRate {
		base := len(dst)
		dst = slices.Grow(dst, n*2)[:base+n*2]
		out := dst[base:]
		_ = out[n*2-1]
		switch ch {
		case 2:
			copy(out, s)
		case 1:
			in := s[:n]
			o := out[:n*2]
			for len(in) >= 4 && len(o) >= 8 {
				_ = in[3]
				_ = o[7]
				x0, x1, x2, x3 := in[0], in[1], in[2], in[3]
				o[0], o[1] = x0, x0
				o[2], o[3] = x1, x1
				o[4], o[5] = x2, x2
				o[6], o[7] = x3, x3
				in = in[4:]
				o = o[8:]
			}
			for i, x := range in {
				o[i*2], o[i*2+1] = x, x
			}
		case 6:
			_ = s[n*6-1]
			in := s
			o := out
			for len(o) >= 4 && len(in) >= 12 {
				_ = o[3]
				_ = in[11]
				c0 := in[2] * surroundHalf
				o[0] = in[0] + c0 + in[4]*surroundHalf
				o[1] = in[1] + c0 + in[5]*surroundHalf
				c1 := in[8] * surroundHalf
				o[2] = in[6] + c1 + in[10]*surroundHalf
				o[3] = in[7] + c1 + in[11]*surroundHalf
				in = in[12:]
				o = o[4:]
			}
			for len(o) >= 2 && len(in) >= 6 {
				c := in[2] * surroundHalf
				o[0] = in[0] + c + in[4]*surroundHalf
				o[1] = in[1] + c + in[5]*surroundHalf
				in = in[6:]
				o = o[2:]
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
		return dst
	}
	if ch == 2 {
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
			d := out[outLen:]
			for len(d) >= 4 {
				pos1 := pos + step
				if pos1 >= fn {
					break
				}
				k0 := int(pos)
				f0 := float32(pos - float64(k0))
				p0 := s[k0*2-2 : k0*2+2]
				l0, r0 := p0[0], p0[1]

				k1 := int(pos1)
				f1 := float32(pos1 - float64(k1))
				p1 := s[k1*2-2 : k1*2+2]
				l1, r1 := p1[0], p1[1]

				_ = d[3]
				d[0] = l0 + (p0[2]-l0)*f0
				d[1] = r0 + (p0[3]-r0)*f0
				d[2] = l1 + (p1[2]-l1)*f1
				d[3] = r1 + (p1[3]-r1)*f1
				d = d[4:]
				outLen += 4
				pos = pos1 + step
			}
			for pos < fn && outLen+2 <= outCap {
				k := int(pos)
				f := float32(pos - float64(k))
				p := s[k*2-2 : k*2+2]
				l0, r0 := p[0], p[1]
				out[outLen] = l0 + (p[2]-l0)*f
				out[outLen+1] = r0 + (p[3]-r0)*f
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
	return v.convert(dst, n, v.readFloat32(s))
}

// convertInterleavedInt16 appends to dst n interleaved int16 frames from s in
// the converter's channels and rate without per-sample closure calls.
func (v *converter) convertInterleavedInt16(dst []float32, s []int16, n int) []float32 {
	if n <= 0 {
		return dst
	}
	ch := v.channels
	s = s[:n*ch]
	if v.rate == server.AudioSampleRate {
		base := len(dst)
		dst = slices.Grow(dst, n*2)[:base+n*2]
		out := dst[base:]
		_ = out[n*2-1]
		switch ch {
		case 2:
			in := s[:n*2]
			o := out[:n*2]
			for len(in) >= 8 && len(o) >= 8 {
				_ = in[7]
				_ = o[7]
				o[0] = float32(in[0]) * int16Scale
				o[1] = float32(in[1]) * int16Scale
				o[2] = float32(in[2]) * int16Scale
				o[3] = float32(in[3]) * int16Scale
				o[4] = float32(in[4]) * int16Scale
				o[5] = float32(in[5]) * int16Scale
				o[6] = float32(in[6]) * int16Scale
				o[7] = float32(in[7]) * int16Scale
				in = in[8:]
				o = o[8:]
			}
			for len(in) > 0 {
				o[0] = float32(in[0]) * int16Scale
				in = in[1:]
				o = o[1:]
			}
		case 1:
			in := s[:n]
			o := out[:n*2]
			for len(in) >= 4 && len(o) >= 8 {
				_ = in[3]
				_ = o[7]
				x0 := float32(in[0]) * int16Scale
				x1 := float32(in[1]) * int16Scale
				x2 := float32(in[2]) * int16Scale
				x3 := float32(in[3]) * int16Scale
				o[0], o[1] = x0, x0
				o[2], o[3] = x1, x1
				o[4], o[5] = x2, x2
				o[6], o[7] = x3, x3
				in = in[4:]
				o = o[8:]
			}
			for i, v0 := range in {
				x := float32(v0) * int16Scale
				o[i*2], o[i*2+1] = x, x
			}
		case 6:
			const surroundScale = int16Scale * surroundHalf
			in := s[:n*6]
			o := out[:n*2]
			for len(o) >= 4 && len(in) >= 12 {
				_ = o[3]
				_ = in[11]
				c0 := float32(in[2]) * surroundScale
				o[0] = float32(in[0])*int16Scale + c0 + float32(in[4])*surroundScale
				o[1] = float32(in[1])*int16Scale + c0 + float32(in[5])*surroundScale
				c1 := float32(in[8]) * surroundScale
				o[2] = float32(in[6])*int16Scale + c1 + float32(in[10])*surroundScale
				o[3] = float32(in[7])*int16Scale + c1 + float32(in[11])*surroundScale
				in = in[12:]
				o = o[4:]
			}
			for len(o) >= 2 && len(in) >= 6 {
				c := float32(in[2]) * surroundScale
				o[0] = float32(in[0])*int16Scale + c + float32(in[4])*surroundScale
				o[1] = float32(in[1])*int16Scale + c + float32(in[5])*surroundScale
				in = in[6:]
				o = o[2:]
			}
		default:
			const surroundScale = int16Scale * surroundHalf
			for i := range n {
				off := i * ch
				l, r := float32(s[off])*int16Scale, float32(s[off+1])*int16Scale
				c := float32(s[off+2]) * surroundScale
				l, r = l+c, r+c
				for k := 4; k+1 < ch; k += 2 {
					l += float32(s[off+k]) * surroundScale
					r += float32(s[off+k+1]) * surroundScale
				}
				out[i*2], out[i*2+1] = l, r
			}
		}
		return dst
	}
	if ch == 2 {
		_ = s[n*2-1]
		step := float64(v.rate) / server.AudioSampleRate
		fn := float64(n)
		s0L, s0R := float32(s[0])*int16Scale, float32(s[1])*int16Scale
		if !v.started {
			v.last[0], v.last[1] = s0L, s0R
			v.pos, v.started = 1, true
		}
		pos := v.pos
		if pos < fn {
			est := int((fn-pos)/step) + 4
			dst = slices.Grow(dst, est*2)
			outLen, outCap := len(dst), cap(dst)
			out := dst[:outCap]
			lLast, rLast := v.last[0], v.last[1]
			for pos < 1 && pos < fn && outLen+2 <= outCap {
				f := float32(pos)
				out[outLen] = lLast + (s0L-lLast)*f
				out[outLen+1] = rLast + (s0R-rLast)*f
				outLen += 2
				pos += step
			}
			d := out[outLen:]
			for len(d) >= 4 {
				pos1 := pos + step
				if pos1 >= fn {
					break
				}
				k0 := int(pos)
				f0 := float32(pos - float64(k0))
				p0 := s[k0*2-2 : k0*2+2]
				l0, r0 := float32(p0[0]), float32(p0[1])

				k1 := int(pos1)
				f1 := float32(pos1 - float64(k1))
				p1 := s[k1*2-2 : k1*2+2]
				l1, r1 := float32(p1[0]), float32(p1[1])

				_ = d[3]
				d[0] = (l0 + (float32(p0[2])-l0)*f0) * int16Scale
				d[1] = (r0 + (float32(p0[3])-r0)*f0) * int16Scale
				d[2] = (l1 + (float32(p1[2])-l1)*f1) * int16Scale
				d[3] = (r1 + (float32(p1[3])-r1)*f1) * int16Scale
				d = d[4:]
				outLen += 4
				pos = pos1 + step
			}
			for pos < fn && outLen+2 <= outCap {
				k := int(pos)
				f := float32(pos - float64(k))
				p := s[k*2-2 : k*2+2]
				l0, r0 := float32(p[0]), float32(p[1])
				out[outLen] = (l0 + (float32(p[2])-l0)*f) * int16Scale
				out[outLen+1] = (r0 + (float32(p[3])-r0)*f) * int16Scale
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
					l0, r0 = float32(s[(k-1)*2])*int16Scale, float32(s[(k-1)*2+1])*int16Scale
				}
				l1, r1 := float32(s[k*2])*int16Scale, float32(s[k*2+1])*int16Scale
				dst = append(dst, l0+(l1-l0)*f, r0+(r1-r0)*f)
			}
		}
		v.pos = pos - fn
		v.last[0], v.last[1] = float32(s[(n-1)*2])*int16Scale, float32(s[(n-1)*2+1])*int16Scale
		return dst
	}
	return v.convert(dst, n, v.readInt16(s))
}

// convertInterleavedInt32 appends to dst n interleaved int32 frames from s in
// the converter's channels and rate without per-sample closure calls.
func (v *converter) convertInterleavedInt32(dst []float32, s []int32, n int) []float32 {
	if n <= 0 {
		return dst
	}
	ch := v.channels
	s = s[:n*ch]
	if v.rate == server.AudioSampleRate {
		base := len(dst)
		dst = slices.Grow(dst, n*2)[:base+n*2]
		out := dst[base:]
		_ = out[n*2-1]
		switch ch {
		case 2:
			in := s[:n*2]
			o := out[:n*2]
			for len(in) >= 8 && len(o) >= 8 {
				_ = in[7]
				_ = o[7]
				o[0] = float32(in[0]) * int32Scale
				o[1] = float32(in[1]) * int32Scale
				o[2] = float32(in[2]) * int32Scale
				o[3] = float32(in[3]) * int32Scale
				o[4] = float32(in[4]) * int32Scale
				o[5] = float32(in[5]) * int32Scale
				o[6] = float32(in[6]) * int32Scale
				o[7] = float32(in[7]) * int32Scale
				in = in[8:]
				o = o[8:]
			}
			for len(in) > 0 {
				o[0] = float32(in[0]) * int32Scale
				in = in[1:]
				o = o[1:]
			}
		case 1:
			in := s[:n]
			o := out[:n*2]
			for len(in) >= 4 && len(o) >= 8 {
				_ = in[3]
				_ = o[7]
				x0 := float32(in[0]) * int32Scale
				x1 := float32(in[1]) * int32Scale
				x2 := float32(in[2]) * int32Scale
				x3 := float32(in[3]) * int32Scale
				o[0], o[1] = x0, x0
				o[2], o[3] = x1, x1
				o[4], o[5] = x2, x2
				o[6], o[7] = x3, x3
				in = in[4:]
				o = o[8:]
			}
			for i, v0 := range in {
				x := float32(v0) * int32Scale
				o[i*2], o[i*2+1] = x, x
			}
		case 6:
			const surroundScale = int32Scale * surroundHalf
			in := s[:n*6]
			o := out[:n*2]
			for len(o) >= 4 && len(in) >= 12 {
				_ = o[3]
				_ = in[11]
				c0 := float32(in[2]) * surroundScale
				o[0] = float32(in[0])*int32Scale + c0 + float32(in[4])*surroundScale
				o[1] = float32(in[1])*int32Scale + c0 + float32(in[5])*surroundScale
				c1 := float32(in[8]) * surroundScale
				o[2] = float32(in[6])*int32Scale + c1 + float32(in[10])*surroundScale
				o[3] = float32(in[7])*int32Scale + c1 + float32(in[11])*surroundScale
				in = in[12:]
				o = o[4:]
			}
			for len(o) >= 2 && len(in) >= 6 {
				c := float32(in[2]) * surroundScale
				o[0] = float32(in[0])*int32Scale + c + float32(in[4])*surroundScale
				o[1] = float32(in[1])*int32Scale + c + float32(in[5])*surroundScale
				in = in[6:]
				o = o[2:]
			}
		default:
			const surroundScale = int32Scale * surroundHalf
			for i := range n {
				off := i * ch
				l, r := float32(s[off])*int32Scale, float32(s[off+1])*int32Scale
				c := float32(s[off+2]) * surroundScale
				l, r = l+c, r+c
				for k := 4; k+1 < ch; k += 2 {
					l += float32(s[off+k]) * surroundScale
					r += float32(s[off+k+1]) * surroundScale
				}
				out[i*2], out[i*2+1] = l, r
			}
		}
		return dst
	}
	if ch == 2 {
		_ = s[n*2-1]
		step := float64(v.rate) / server.AudioSampleRate
		fn := float64(n)
		s0L, s0R := float32(s[0])*int32Scale, float32(s[1])*int32Scale
		if !v.started {
			v.last[0], v.last[1] = s0L, s0R
			v.pos, v.started = 1, true
		}
		pos := v.pos
		if pos < fn {
			est := int((fn-pos)/step) + 4
			dst = slices.Grow(dst, est*2)
			outLen, outCap := len(dst), cap(dst)
			out := dst[:outCap]
			lLast, rLast := v.last[0], v.last[1]
			for pos < 1 && pos < fn && outLen+2 <= outCap {
				f := float32(pos)
				out[outLen] = lLast + (s0L-lLast)*f
				out[outLen+1] = rLast + (s0R-rLast)*f
				outLen += 2
				pos += step
			}
			d := out[outLen:]
			for len(d) >= 4 {
				pos1 := pos + step
				if pos1 >= fn {
					break
				}
				k0 := int(pos)
				f0 := float32(pos - float64(k0))
				p0 := s[k0*2-2 : k0*2+2]
				l0, r0 := float32(p0[0]), float32(p0[1])

				k1 := int(pos1)
				f1 := float32(pos1 - float64(k1))
				p1 := s[k1*2-2 : k1*2+2]
				l1, r1 := float32(p1[0]), float32(p1[1])

				_ = d[3]
				d[0] = (l0 + (float32(p0[2])-l0)*f0) * int32Scale
				d[1] = (r0 + (float32(p0[3])-r0)*f0) * int32Scale
				d[2] = (l1 + (float32(p1[2])-l1)*f1) * int32Scale
				d[3] = (r1 + (float32(p1[3])-r1)*f1) * int32Scale
				d = d[4:]
				outLen += 4
				pos = pos1 + step
			}
			for pos < fn && outLen+2 <= outCap {
				k := int(pos)
				f := float32(pos - float64(k))
				p := s[k*2-2 : k*2+2]
				l0, r0 := float32(p[0]), float32(p[1])
				out[outLen] = (l0 + (float32(p[2])-l0)*f) * int32Scale
				out[outLen+1] = (r0 + (float32(p[3])-r0)*f) * int32Scale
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
					l0, r0 = float32(s[(k-1)*2])*int32Scale, float32(s[(k-1)*2+1])*int32Scale
				}
				l1, r1 := float32(s[k*2])*int32Scale, float32(s[k*2+1])*int32Scale
				dst = append(dst, l0+(l1-l0)*f, r0+(r1-r0)*f)
			}
		}
		v.pos = pos - fn
		v.last[0], v.last[1] = float32(s[(n-1)*2])*int32Scale, float32(s[(n-1)*2+1])*int32Scale
		return dst
	}
	return v.convert(dst, n, v.readInt32(s))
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
			o := out[:n*2]
			for len(pl) >= 8 && len(pr) >= 8 && len(o) >= 16 {
				_ = pl[7]
				_ = pr[7]
				_ = o[15]
				o[0], o[1] = pl[0], pr[0]
				o[2], o[3] = pl[1], pr[1]
				o[4], o[5] = pl[2], pr[2]
				o[6], o[7] = pl[3], pr[3]
				o[8], o[9] = pl[4], pr[4]
				o[10], o[11] = pl[5], pr[5]
				o[12], o[13] = pl[6], pr[6]
				o[14], o[15] = pl[7], pr[7]
				pl = pl[8:]
				pr = pr[8:]
				o = o[16:]
			}
			for i := range pl {
				o[i*2], o[i*2+1] = pl[i], pr[i]
			}
		case 1:
			p0 := planes[0][:n]
			o := out[:n*2]
			for len(p0) >= 4 && len(o) >= 8 {
				_ = p0[3]
				_ = o[7]
				x0, x1, x2, x3 := p0[0], p0[1], p0[2], p0[3]
				o[0], o[1] = x0, x0
				o[2], o[3] = x1, x1
				o[4], o[5] = x2, x2
				o[6], o[7] = x3, x3
				p0 = p0[4:]
				o = o[8:]
			}
			for i, x := range p0 {
				o[i*2], o[i*2+1] = x, x
			}
		case 6:
			p0, p1, p2, p4, p5 := planes[0][:n], planes[1][:n], planes[2][:n], planes[4][:n], planes[5][:n]
			o := out[:n*2]
			for len(p0) >= 4 && len(p1) >= 4 && len(p2) >= 4 && len(p4) >= 4 && len(p5) >= 4 && len(o) >= 8 {
				_ = p0[3]
				_ = p1[3]
				_ = p2[3]
				_ = p4[3]
				_ = p5[3]
				_ = o[7]
				c0 := p2[0] * surroundHalf
				o[0] = p0[0] + c0 + p4[0]*surroundHalf
				o[1] = p1[0] + c0 + p5[0]*surroundHalf
				c1 := p2[1] * surroundHalf
				o[2] = p0[1] + c1 + p4[1]*surroundHalf
				o[3] = p1[1] + c1 + p5[1]*surroundHalf
				c2 := p2[2] * surroundHalf
				o[4] = p0[2] + c2 + p4[2]*surroundHalf
				o[5] = p1[2] + c2 + p5[2]*surroundHalf
				c3 := p2[3] * surroundHalf
				o[6] = p0[3] + c3 + p4[3]*surroundHalf
				o[7] = p1[3] + c3 + p5[3]*surroundHalf
				p0, p1, p2, p4, p5 = p0[4:], p1[4:], p2[4:], p4[4:], p5[4:]
				o = o[8:]
			}
			for i := range p0 {
				c := p2[i] * surroundHalf
				o[i*2] = p0[i] + c + p4[i]*surroundHalf
				o[i*2+1] = p1[i] + c + p5[i]*surroundHalf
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
	if ch == 2 {
		pl, pr := planes[0][:n], planes[1][:n]
		_ = pl[n-1]
		_ = pr[n-1]
		step := float64(v.rate) / server.AudioSampleRate
		fn := float64(n)
		if !v.started {
			v.last[0], v.last[1] = pl[0], pr[0]
			v.pos, v.started = 1, true
		}
		pos := v.pos
		if pos < fn {
			est := int((fn-pos)/step) + 4
			dst = slices.Grow(dst, est*2)
			outLen, outCap := len(dst), cap(dst)
			out := dst[:outCap]
			s0L, s0R := pl[0], pr[0]
			lLast, rLast := v.last[0], v.last[1]
			for pos < 1 && pos < fn && outLen+2 <= outCap {
				f := float32(pos)
				out[outLen] = lLast + (s0L-lLast)*f
				out[outLen+1] = rLast + (s0R-rLast)*f
				outLen += 2
				pos += step
			}
			d := out[outLen:]
			for len(d) >= 4 {
				pos1 := pos + step
				if pos1 >= fn {
					break
				}
				k0 := int(pos)
				f0 := float32(pos - float64(k0))
				l0, r0 := pl[k0-1], pr[k0-1]

				k1 := int(pos1)
				f1 := float32(pos1 - float64(k1))
				l1, r1 := pl[k1-1], pr[k1-1]

				_ = d[3]
				d[0] = l0 + (pl[k0]-l0)*f0
				d[1] = r0 + (pr[k0]-r0)*f0
				d[2] = l1 + (pl[k1]-l1)*f1
				d[3] = r1 + (pr[k1]-r1)*f1
				d = d[4:]
				outLen += 4
				pos = pos1 + step
			}
			for pos < fn && outLen+2 <= outCap {
				k := int(pos)
				f := float32(pos - float64(k))
				l0, r0 := pl[k-1], pr[k-1]
				out[outLen] = l0 + (pl[k]-l0)*f
				out[outLen+1] = r0 + (pr[k]-r0)*f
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
					l0, r0 = pl[k-1], pr[k-1]
				}
				dst = append(dst, l0+(pl[k]-l0)*f, r0+(pr[k]-r0)*f)
			}
		}
		v.pos = pos - fn
		v.last[0], v.last[1] = pl[n-1], pr[n-1]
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
