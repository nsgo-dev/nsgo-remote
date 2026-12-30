package client

import (
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo/audio"
	"github.com/nsgo-dev/nsgo/core"
)

// The format of the sound a session plays: interleaved float32 samples from
// -1 to 1, as AudioDecoder returns them and RenderAudio fills them.
const (
	AudioSampleRate = wire.AudioSampleRate
	AudioChannels   = wire.AudioChannels
)

// AudioDecoder decodes the server's sound packets into the sound's format.
type AudioDecoder interface {
	Decode(packet []byte) ([]float32, error)
	Close() error
}

// NewOpusDecoder opens NSGo Media's Opus decoder for the sound, which
// sessions use unless Config.AudioDecoder says otherwise.
func NewOpusDecoder() (AudioDecoder, error) {
	d, err := codec.NewAudioDecoder(codec.AudioDecoderConfig{Codec: codec.Opus, SampleRate: AudioSampleRate, Channels: AudioChannels})
	if err != nil {
		return nil, err
	}
	return d, nil
}

// HasAudio reports whether the server sends its sound, which RenderAudio
// plays.
func (s *Session) HasAudio() bool { return s.audio != nil && s.caps.Has(wire.CapAudio) }

// RenderAudio fills buf with the server's sound in the sound's format, as
// an audio output pulls it, and returns the frames it filled: all of them,
// silent where no sound is due. It never blocks or allocates, so it can
// run on an audio thread, and View plays a session through it; call it from
// one goroutine at a time.
func (s *Session) RenderAudio(buf []float32) int {
	if s.audio == nil {
		clear(buf)
		return len(buf) / AudioChannels
	}
	return s.audio.render(buf)
}

// SetAudioLatency tells the session how long the output takes from
// RenderAudio to the speaker, which it plays the sound that much earlier
// for, so the sound keeps to the picture.
func (s *Session) SetAudioLatency(d time.Duration) {
	if s.audio != nil {
		s.audio.outLatency.Store(int64(d))
	}
}

// SetMuted silences the sound, or plays it again, while it keeps its place
// beside the picture.
func (s *Session) SetMuted(muted bool) {
	if s.audio != nil {
		s.audio.muted.Store(muted)
	}
}

// Muted reports whether SetMuted silenced the sound.
func (s *Session) Muted() bool { return s.audio != nil && s.audio.muted.Load() }

// playAudio plays s's sound through an output of cx's while cx lasts, and
// tells s the output's latency.
func playAudio(cx *core.Scope, s *Session) {
	var out *audio.Output
	out, err := audio.NewOutput(cx, audio.OutputConfig{
		SampleRate: AudioSampleRate, Channels: AudioChannels, Latency: 20 * time.Millisecond,
		Render: s.RenderAudio,
		// An output paused by another device or app plays on once it can.
		OnInterrupt: func(error) { out.Start() },
	})
	if err != nil || out.Start() != nil {
		return // the session drops the sound nobody plays
	}
	var stop func() bool
	var tick func()
	tick = func() {
		s.SetAudioLatency(out.Latency())
		stop = cx.AfterFunc(time.Second, tick)
	}
	tick()
	cx.Cleanup(func() { stop() })
}

// The sound's ring and how its playback keeps to the picture.
const (
	// ringFrames holds well over the longest delay the sound keeps.
	ringFrames = 1 << 15
	// audioMaxDelay bounds the delay from capture to speaker the sound
	// keeps, however late the picture or the packets.
	audioMaxDelay = 300 * time.Millisecond
	// audioMargin is kept beyond the packets' lateness, for the output's
	// pulls and the jitter the window missed.
	audioMargin = 15 * time.Millisecond
	// audioLate and audioEarly are how far behind or ahead of its time the
	// sound may fall before it catches up at once, dropping packets or
	// playing silence, rather than by its pace.
	audioLate  = 60 * time.Millisecond
	audioEarly = 40 * time.Millisecond
	// audioGap is a pause in the packets after which the sound starts over
	// at its time, as when the server played nothing.
	audioGap = 500 * time.Millisecond
	// audioMaxSpeed bounds how much faster or slower the sound plays to
	// catch up, 1%, too little to hear, and audioGain sets how far a
	// second of error moves it.
	audioMaxSpeed = 0.01
	audioGain     = 0.5
	// audioWindow is how many packets' lateness the delay follows.
	audioWindow = 200
	// assumedLate is how late the first packets are taken to arrive before
	// the heartbeats measure the server's clock.
	assumedLate = 20 * time.Millisecond
)

// audioPlayer keeps a session's sound between the receive worker, which
// decodes packets into its ring, and the output pulling RenderAudio. The
// two meet only through the ring's atomic counts.
//
// Each sample plays when the server's clock reads its capture time plus the
// delay: the picture's latency, so the two keep in step, or more when the
// packets need it to come in time. The worker compares when the packet it
// adds will play, from the server's clock as the heartbeats estimate it,
// the frames ahead of it in the ring and the output's latency, with when
// it should, and plays the sound a little faster or slower by resampling
// until they agree. The error never adds up: the output's clock, the
// capture's and the two machines' all drifting apart only moves the pace.
type audioPlayer struct {
	ring          []float32
	written, read atomic.Uint64 // frames, ever
	short         atomic.Uint64 // frames the output found missing
	muted         atomic.Bool
	outLatency    atomic.Int64
	// pull is the frames the output last pulled: the ring drains a pull at
	// a time, so a frame waits half of one longer than its place says.
	pull atomic.Int64

	// The rest is the receive worker's.
	open   func() (AudioDecoder, error)
	dec    AudioDecoder
	failed bool
	sync   audioSync
	out    []float32
}

func newAudioPlayer(open func() (AudioDecoder, error)) *audioPlayer {
	if open == nil {
		open = NewOpusDecoder
	}
	return &audioPlayer{ring: make([]float32, ringFrames*AudioChannels), open: open}
}

// packet decodes and queues a packet the server sent.
func (p *audioPlayer) packet(conn *wire.Conn, m *wire.Audio) {
	if p.failed {
		return
	}
	if p.dec == nil {
		dec, err := p.open()
		if err != nil {
			p.failed = true // a client that cannot decode plays nothing
			return
		}
		p.dec = dec
	}
	pcm, err := p.dec.Decode(m.Data)
	if err != nil || len(pcm) < AudioChannels {
		return // the gap it leaves is filled with silence
	}
	local := conn.Clock(time.Now())
	peer, ok := conn.PeerClock()
	p.push(m.Time, local, peer, ok, pcm)
}

// picture hears the latency of a picture decoded, which the sound's delay
// follows.
func (p *audioPlayer) picture(latency time.Duration) { p.sync.picture(latency) }

func (p *audioPlayer) close() {
	if p.dec != nil {
		p.dec.Close()
		p.dec = nil
	}
}

// buffered is how long the ring's frames take to play.
func (p *audioPlayer) buffered() time.Duration {
	return framesDuration(int(p.written.Load() - p.read.Load()))
}

// push queues pcm, captured from t on the server's clock, at local on this
// end's session clock, when the server's clock read peer if ok.
func (p *audioPlayer) push(t, local, peer int64, ok bool, pcm []float32) {
	pcm = pcm[:len(pcm)/AudioChannels*AudioChannels]
	sy := &p.sync
	wait := time.Duration(p.outLatency.Load()) + framesDuration(int(p.pull.Load())/2)
	act := sy.plan(t, local, peer, ok, len(pcm)/AudioChannels, p.buffered(), wait, p.short.Load())
	if act.silence > 0 {
		p.write(nil, act.silence)
	}
	if act.skip >= len(pcm)/AudioChannels {
		return
	}
	pcm = pcm[act.skip*AudioChannels:]
	if act.reset {
		sy.rs.reset()
	}
	p.out = sy.rs.process(pcm, act.step, p.out[:0])
	p.write(p.out, len(p.out)/AudioChannels)
}

// write puts n frames into the ring, pcm's or silence for nil, as many as
// it has room for.
func (p *audioPlayer) write(pcm []float32, n int) {
	w := p.written.Load()
	n = min(n, ringFrames-int(w-p.read.Load()))
	for done := 0; done < n; {
		at := int(w+uint64(done)) & (ringFrames - 1)
		k := min(n-done, ringFrames-at)
		dst := p.ring[at*AudioChannels : (at+k)*AudioChannels]
		if pcm == nil {
			clear(dst)
		} else {
			copy(dst, pcm[done*AudioChannels:])
		}
		done += k
	}
	p.written.Store(w + uint64(n))
}

// render fills buf from the ring, and with silence past what it holds.
func (p *audioPlayer) render(buf []float32) int {
	want := len(buf) / AudioChannels
	p.pull.Store(int64(want))
	r := p.read.Load()
	w := p.written.Load()
	n := min(want, int(w-r))
	if p.muted.Load() {
		clear(buf)
	} else {
		for done := 0; done < n; {
			at := int(r+uint64(done)) & (ringFrames - 1)
			k := min(n-done, ringFrames-at)
			copy(buf[done*AudioChannels:], p.ring[at*AudioChannels:(at+k)*AudioChannels])
			done += k
		}
		clear(buf[n*AudioChannels:])
	}
	p.read.Store(r + uint64(n))
	if n < want && w > 0 {
		p.short.Add(uint64(want - n))
	}
	return want
}

func framesDuration(n int) time.Duration {
	return time.Duration(int64(n) * int64(time.Second) / AudioSampleRate)
}

func durationFrames(d time.Duration) int {
	return int(int64(d) * AudioSampleRate / int64(time.Second))
}

// audioSync decides how each packet joins the ring.
type audioSync struct {
	primed bool
	// next is when, on the server's clock, the next packet's sound starts
	// if none is missing.
	next int64
	// offset is the server's clock less this end's, smoothed over the
	// heartbeats' estimates; measured says it came from them.
	offset   float64
	measured bool
	hasClock bool
	// err is the smoothed time, in seconds, the sound plays late by.
	err float64
	// video is the pictures' smoothed latency in seconds, and hasVideo
	// says one was measured.
	video    float64
	hasVideo bool
	// late holds the last packets' lateness, and lateHigh its 95th
	// percentile, in seconds.
	late     []float64
	lateNext int
	lateHigh float64
	sorted   []float64
	// delay is the delay from capture to speaker kept, in seconds.
	delay float64
	short uint64
	rs    resampler
	// Counts for tests and statistics.
	skipped, filled int
}

// audioAction says how a packet joins the ring: after silence frames of
// silence, without its first skip frames, resampled to play step times its
// pace, with the resampler reset first.
type audioAction struct {
	silence, skip int
	step          float64
	reset         bool
}

func (sy *audioSync) picture(latency time.Duration) {
	s := latency.Seconds()
	if !sy.hasVideo {
		sy.video, sy.hasVideo = s, true
		return
	}
	sy.video += 0.05 * (s - sy.video)
}

// plan decides how the packet of frames captured at t joins a ring of
// buffered frames before an output of outLatency, which has found short
// frames missing so far.
func (sy *audioSync) plan(t, local, peer int64, ok bool, frames int, buffered, outLatency time.Duration, short uint64) audioAction {
	switch {
	case ok && !sy.measured:
		sy.offset, sy.measured, sy.hasClock = float64(peer-local), true, true
	case ok:
		sy.offset += 0.01 * (float64(peer-local) - sy.offset)
	case !sy.hasClock:
		sy.offset, sy.hasClock = float64(t+int64(assumedLate)-local), true
	}
	late := (float64(local) + sy.offset - float64(t)) / 1e9
	sy.noteLate(late)
	target := sy.lateHigh + outLatency.Seconds() + audioMargin.Seconds()
	if sy.hasVideo && sy.video > target {
		target = sy.video
	}
	target = min(target, audioMaxDelay.Seconds())
	dur := float64(frames) / AudioSampleRate
	act := audioAction{step: 1}

	if sy.primed {
		gap := float64(t-sy.next) / 1e9
		switch {
		case short != sy.short, gap > audioGap.Seconds(), gap < -audioGap.Seconds():
			// The output ran dry or the packets paused: start over.
			sy.primed = false
		case gap > 2.5e-3:
			// Packets went missing: silence keeps the rest in time.
			act.silence = durationFrames(time.Duration(gap * 1e9))
			buffered += framesDuration(act.silence)
		}
	}
	sy.short = short
	sy.next = t + int64(dur*1e9)

	if !sy.primed {
		// Start at the delay: silence before an early packet, or a late
		// one's first frames dropped.
		sy.delay = target
		e := late + buffered.Seconds() + outLatency.Seconds() - sy.delay
		if e < 0 {
			act.silence += int(-e * AudioSampleRate)
		} else {
			act.skip = int(e * AudioSampleRate)
		}
		sy.primed, sy.err, act.reset = act.skip < frames, 0, true
		return act
	}

	// The delay rises at once to keep the packets in time, and falls
	// slowly, so a burst of late ones keeps it up a while.
	if target > sy.delay {
		sy.delay += 0.1 * (target - sy.delay)
	} else {
		sy.delay += 0.01 * (target - sy.delay)
	}
	e := late + buffered.Seconds() + outLatency.Seconds() - sy.delay
	sy.err += 0.02 * (e - sy.err)
	switch {
	case e > audioLate.Seconds() && sy.err > audioLate.Seconds()/2:
		// Far behind, as after the stream stalled: the packet goes.
		act.skip = frames
		sy.err -= dur
		sy.skipped++
		return act
	case e < -audioEarly.Seconds() && sy.err < -audioEarly.Seconds()/2:
		act.silence += int(-e * AudioSampleRate)
		sy.err = 0
		sy.filled++
		return act
	}
	act.step = 1 + max(-audioMaxSpeed, min(audioMaxSpeed, sy.err*audioGain))
	return act
}

// noteLate adds a packet's lateness to the window and, every few packets,
// takes its 95th percentile.
func (sy *audioSync) noteLate(late float64) {
	if len(sy.late) < audioWindow {
		sy.late = append(sy.late, late)
	} else {
		sy.late[sy.lateNext] = late
		sy.lateNext = (sy.lateNext + 1) % audioWindow
	}
	n := len(sy.late)
	if full := n == audioWindow; (!full && (n < 20 || n%10 == 0)) || (full && sy.lateNext%10 == 0) {
		idx := (n - 1) * 95 / 100
		m := n - idx
		var top [12]float64
		if m <= len(top) {
			copy(top[:m], sy.late[:m])
			for i := 1; i < m; i++ {
				v := top[i]
				j := i
				for j > 0 && top[j-1] > v {
					top[j] = top[j-1]
					j--
				}
				top[j] = v
			}
			for _, v := range sy.late[m:] {
				if v > top[0] {
					j := 0
					for j+1 < m && top[j+1] < v {
						top[j] = top[j+1]
						j++
					}
					top[j] = v
				}
			}
			sy.lateHigh = top[0]
			return
		}
		sy.sorted = append(sy.sorted[:0], sy.late...)
		slices.Sort(sy.sorted)
		sy.lateHigh = sy.sorted[idx]
	}
}

// resampler plays interleaved stereo at a pace, interpolating the frames
// between with cubic Hermite curves; it keeps the frames it still needs
// between calls, so the sound flows on across packets.
type resampler struct {
	buf []float32
	// pos is where, in buf's frames, the next frame out falls; started
	// says buf holds the frame before it.
	pos     float64
	started bool
}

func (r *resampler) reset() { r.buf, r.started = r.buf[:0], false }

// process takes in and appends to out the frames due at step input frames
// for each one out.
func (r *resampler) process(in []float32, step float64, out []float32) []float32 {
	if len(in) < AudioChannels {
		return out
	}
	if !r.started {
		// The first frame stands in for the one before it.
		r.buf = append(r.buf[:0], in[:AudioChannels]...)
		r.pos, r.started = 1, true
	}
	r.buf = append(r.buf, in...)
	buf := r.buf
	n := len(buf) / AudioChannels
	pos := r.pos
	if step == 1 && pos == math.Trunc(pos) {
		start := int(pos)
		if count := n - 2 - start; count > 0 {
			out = append(out, buf[start*AudioChannels:(start+count)*AudioChannels]...)
			pos += float64(count)
		}
	} else if limit := n - 2; limit > 0 && step > 0 {
		_ = buf[n*2-1]
		limF := float64(limit)
		if pos < limF {
			count := int((limF - pos) / step)
			for pos+float64(count)*step < limF {
				count++
			}
			for count > 0 && int(pos+float64(count-1)*step) >= limit {
				count--
			}
			if count > 0 {
				baseOut := len(out)
				out = slices.Grow(out, count*AudioChannels)[:baseOut+count*AudioChannels]
				d := out[baseOut:]
				_ = d[count*AudioChannels-1]
				if pos >= 1 && pos < float64(1<<30) && step < float64(1<<30) {
					const fpScale = float64(1 << 32)
					const invFP = float32(1.0 / (1 << 32))
					phase := uint64(math.Round(pos * fpScale))
					stepFP := uint64(math.Round(step * fpScale))
					for range count {
						i := int(phase >> 32)
						f := float32(uint32(phase)) * invFP
						if i >= limit {
							i = limit - 1
							f = 1
						}
						f2 := f * f
						f3 := f2 * f
						w3 := 0.5 * (f3 - f2)
						w0 := 0.5*(f2-f) - w3
						w1 := 3*w3 - f2 + 1
						w2 := 1 - w0 - w1 - w3
						b := buf[i*2-2 : i*2+6]
						d[0] = w0*b[0] + w1*b[2] + w2*b[4] + w3*b[6]
						d[1] = w0*b[1] + w1*b[3] + w2*b[5] + w3*b[7]
						d = d[2:]
						phase += stepFP
					}
					pos += float64(count) * step
				} else {
					for range count {
						i := int(pos)
						f := float32(pos - float64(i))
						f2 := f * f
						f3 := f2 * f
						w3 := 0.5 * (f3 - f2)
						w0 := 0.5*(f2-f) - w3
						w1 := 3*w3 - f2 + 1
						w2 := 1 - w0 - w1 - w3
						b := buf[i*2-2 : i*2+6]
						d[0] = w0*b[0] + w1*b[2] + w2*b[4] + w3*b[6]
						d[1] = w0*b[1] + w1*b[3] + w2*b[5] + w3*b[7]
						d = d[2:]
						pos += step
					}
				}
			}
		}
	}
	r.pos = pos
	// Keep the frame before the next one out and those after it.
	keep := int(r.pos) - 1
	if keep > 0 {
		r.buf = r.buf[:copy(r.buf, r.buf[min(keep, n)*AudioChannels:])]
		r.pos -= float64(keep)
	}
	return out
}

// hermite interpolates between y1 and y2 at f, from 0 to 1, with the
// slopes y0 and y3 give.
func hermite(y0, y1, y2, y3, f float32) float32 {
	c1 := 0.5 * (y2 - y0)
	c2 := y0 - 2.5*y1 + 2*y2 - 0.5*y3
	c3 := 0.5*(y3-y0) + 1.5*(y1-y2)
	return ((c3*f+c2)*f+c1)*f + y1
}
