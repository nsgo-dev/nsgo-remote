package client

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// audioSim plays an hour of sound through an audioPlayer as a session
// would, on simulated clocks: the server's capture clock, the server's own,
// the client's and its output device's each run at their own pace. Every
// sample carries its capture time on the server's clock, the seconds'
// fraction on the left and their whole number on the right, so what the
// output plays tells how long after its capture it plays.
type audioSim struct {
	// captureSkew, clockSkew and deviceSkew are how much faster than
	// nominal the server's capture clock runs against the server's clock,
	// the server's clock against the client's, and the output device
	// against the client's clock.
	captureSkew, clockSkew, deviceSkew float64
	// jitter is the most a packet's trip adds to the least.
	jitter time.Duration
	// stall, when set, holds every packet sent in the stall's second, from
	// the time it names, until the second ends.
	stall time.Duration
	// lose drops every packet whose number it returns true for.
	lose func(n int) bool
	// video is the pictures' latency, none when zero.
	video time.Duration
	// clockError bounds the heartbeats' error estimating the server's
	// clock.
	clockError time.Duration
	length     time.Duration
	outLatency time.Duration
}

// audioResult is what the output played: each pull's delay from capture
// to speaker, and when it was pulled.
type audioResult struct {
	at, delay []float64 // seconds
	player    *audioPlayer
}

func (sim audioSim) run(t *testing.T) audioResult {
	t.Helper()
	rng := rand.New(rand.NewPCG(1, 2))
	p := newAudioPlayer(nil)
	p.outLatency.Store(int64(sim.outLatency))
	const frames = 480
	const pull = 512
	const offset = 1234.5 // the server's clock less the client's at zero, in seconds
	// server is the server's clock at the client's c.
	server := func(c float64) float64 { return c*(1+sim.clockSkew) + offset }
	// captured is when, on the server's clock, sample i was captured.
	captured := func(i int64) float64 {
		return float64(i) / (AudioSampleRate * (1 + sim.captureSkew))
	}
	// Each packet goes once its last sample is captured, and arrives after
	// it in order, as over one stream.
	var res audioResult
	res.player = p
	var (
		n          int
		arrive     float64
		nextPull   float64
		clockErr   float64
		nextBeat   float64
		pcm        = make([]float32, frames*AudioChannels)
		buf        = make([]float32, pull*AudioChannels)
		pullPeriod = pull / (AudioSampleRate * (1 + sim.deviceSkew))
		end        = sim.length.Seconds()
	)
	for {
		start := captured(int64(n) * frames)
		sent := (captured(int64(n+1)*frames) + 2e-3) / (1 + sim.clockSkew)
		trip := 2e-3 + rng.Float64()*sim.jitter.Seconds()
		at := sent + trip
		if sim.stall > 0 {
			if s := sim.stall.Seconds(); sent >= s && sent < s+1 {
				at = max(at, s+1)
			}
		}
		arrive = max(arrive, at)
		if arrive > end {
			break
		}
		// The output pulls what came before the packet arrives.
		for nextPull < arrive {
			p.render(buf)
			l, r := float64(buf[0]), float64(buf[1])
			if (l != 0 || r != 0) && r == math.Floor(r) && l >= 0 && l < 1 {
				played := server(nextPull + sim.outLatency.Seconds())
				res.at = append(res.at, nextPull)
				res.delay = append(res.delay, played-(r+l))
			}
			nextPull += pullPeriod
		}
		if sim.video > 0 {
			p.picture(sim.video)
		}
		if sim.lose != nil && sim.lose(n) {
			n++
			continue
		}
		for i := range frames {
			c := captured(int64(n)*frames+int64(i)) + offset
			whole := math.Floor(c)
			pcm[2*i], pcm[2*i+1] = float32(c-whole), float32(whole)
		}
		if arrive >= nextBeat {
			clockErr = (rng.Float64()*2 - 1) * sim.clockError.Seconds()
			nextBeat += 1
		}
		local := int64(arrive * 1e9)
		peer := int64((server(arrive) + clockErr) * 1e9)
		p.push(int64((start+offset)*1e9), local, peer, true, pcm)
		n++
	}
	return res
}

// between returns the delays played from one time to another, in seconds.
func (r audioResult) between(from, to float64) []float64 {
	var out []float64
	for i, at := range r.at {
		if at >= from && at < to {
			out = append(out, r.delay[i])
		}
	}
	return out
}

func meanOf(v []float64) float64 {
	var s float64
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

func spreadOf(v []float64) (lo, hi float64) {
	lo, hi = math.Inf(1), math.Inf(-1)
	for _, x := range v {
		lo, hi = min(lo, x), max(hi, x)
	}
	return lo, hi
}

// TestAudioNoDriftOverAnHour plays an hour on clocks drifting hundreds of
// parts per million apart, which unchecked would leave the sound over a
// second off, and checks the delay from capture to speaker stays where it
// settled, never wandering, and the output never ran dry.
func TestAudioNoDriftOverAnHour(t *testing.T) {
	sim := audioSim{
		captureSkew: 300e-6, clockSkew: -200e-6, deviceSkew: -250e-6,
		jitter: 8 * time.Millisecond, clockError: 2 * time.Millisecond,
		length: time.Hour, outLatency: 10 * time.Millisecond,
	}
	if testing.Short() {
		sim.length = 10 * time.Minute
	}
	r := sim.run(t)
	end := sim.length.Seconds()
	first, last := r.between(30, 330), r.between(end-300, end)
	if len(first) == 0 || len(last) == 0 {
		t.Fatalf("played %d pulls", len(r.at))
	}
	a, b := meanOf(first), meanOf(last)
	t.Logf("delay %.1f ms over the first five minutes, %.1f ms over the last", a*1e3, b*1e3)
	if math.Abs(b-a) > 2e-3 {
		t.Errorf("the delay drifted %.2f ms over the hour", (b-a)*1e3)
	}
	lo, hi := spreadOf(r.between(30, end))
	if hi-lo > 15e-3 {
		t.Errorf("the delay ranged from %.1f to %.1f ms", lo*1e3, hi*1e3)
	}
	if d := r.player.sync.delay; math.Abs(b-d) > 5e-3 {
		t.Errorf("played %.1f ms after capture, aiming at %.1f", b*1e3, d*1e3)
	}
	if lo < 0 || hi > audioMaxDelay.Seconds() {
		t.Errorf("the delay left 0 to %v: %.1f to %.1f ms", audioMaxDelay, lo*1e3, hi*1e3)
	}
	if s := r.player.short.Load(); s > 0 {
		t.Errorf("the output found %d frames missing", s)
	}
	if sy := r.player.sync; sy.skipped+sy.filled > 0 {
		t.Errorf("caught up at once %d times", sy.skipped+sy.filled)
	}
}

// TestAudioFollowsPicture checks the sound waits for a picture later than
// its own packets.
func TestAudioFollowsPicture(t *testing.T) {
	sim := audioSim{
		jitter: 2 * time.Millisecond, length: time.Minute, outLatency: 10 * time.Millisecond,
		video: 120 * time.Millisecond,
	}
	r := sim.run(t)
	got := meanOf(r.between(20, 60))
	if math.Abs(got-0.120) > 3e-3 {
		t.Errorf("played %.1f ms after capture, want the picture's 120 ms", got*1e3)
	}
}

// TestAudioCatchesUp checks lost packets keep the sound in time, and a
// stalled stream, which leaves a burst of late packets, makes the sound
// catch up within seconds rather than stay late.
func TestAudioCatchesUp(t *testing.T) {
	sim := audioSim{
		jitter: 2 * time.Millisecond, length: 90 * time.Second, outLatency: 10 * time.Millisecond,
		lose:  func(n int) bool { return n%97 == 0 || (n >= 2000 && n < 2005) },
		stall: 40 * time.Second,
	}
	r := sim.run(t)
	before := meanOf(r.between(10, 39))
	lo, hi := spreadOf(r.between(10, 39))
	if hi-lo > 6e-3 {
		t.Errorf("with lost packets the delay ranged from %.1f to %.1f ms", lo*1e3, hi*1e3)
	}
	after := meanOf(r.between(50, 90))
	if math.Abs(after-before) > 5e-3 {
		t.Errorf("a stall moved the delay from %.1f to %.1f ms", before*1e3, after*1e3)
	}
	if late := r.between(41, 44); len(late) > 0 {
		if _, hi := spreadOf(late); hi > audioMaxDelay.Seconds()+0.02 {
			t.Errorf("after the stall the sound played %.0f ms late", hi*1e3)
		}
	}
}

// TestResamplerPace checks the resampler passes the sound through at its
// own pace and plays it faster or slower by the step, smoothly across
// packets.
func TestResamplerPace(t *testing.T) {
	for _, step := range []float64{1, 1.01, 0.99} {
		var r resampler
		var out []float32
		in := make([]float32, 480*AudioChannels)
		for k := range 100 {
			for i := range 480 {
				v := float32(k*480+i) / 48000
				in[2*i], in[2*i+1] = v, -v
			}
			out = r.process(in, step, out)
		}
		got := len(out) / AudioChannels
		if want := int(48000 / step); got < want-4 || got > want+1 {
			t.Errorf("step %v: %d frames out of 48000, want %d", step, got, want)
		}
		for i := range got {
			want := float32(float64(i) * step / 48000)
			if d := out[2*i] - want; d > 1e-5 || d < -1e-5 || out[2*i+1] != -out[2*i] {
				t.Fatalf("step %v: frame %d is %v, %v; want %v", step, i, out[2*i], out[2*i+1], want)
			}
		}
	}
}

// TestRenderMuted checks a muted session plays silence and keeps its
// place.
func TestRenderMuted(t *testing.T) {
	s := &Session{audio: newAudioPlayer(nil)}
	s.audio.write([]float32{1, 1, 2, 2, 3, 3, 4, 4}, 4)
	s.SetMuted(true)
	buf := make([]float32, 4)
	if n := s.RenderAudio(buf); n != 2 || buf[0] != 0 || buf[3] != 0 {
		t.Errorf("muted: %d frames %v", n, buf)
	}
	s.SetMuted(false)
	if s.RenderAudio(buf); buf[0] != 3 || buf[3] != 4 {
		t.Errorf("unmuted: %v, want the frames after the muted ones", buf)
	}
	if !(&Session{}).Muted() && (&Session{}).RenderAudio(buf) != 2 {
		t.Error("a session without sound renders no silence")
	}
}
