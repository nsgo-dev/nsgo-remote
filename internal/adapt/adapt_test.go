package adapt

import (
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

const mbps = 1_000_000

// clock steps a controller through windows of counters.
type clock struct {
	t  *testing.T
	c  *Controller
	at time.Time
	st wire.Stats
}

func newClock(t *testing.T, max int) *clock {
	c := New(Config{})
	c.SetMax(max)
	k := &clock{t: t, c: c, at: time.Unix(0, 0)}
	c.Update(k.at, k.st)
	return k
}

// window adds a window of counters and reports whether the controller
// changed.
func (k *clock) window(d wire.Stats) bool {
	k.at = k.at.Add(250 * time.Millisecond)
	k.st.Pictures += d.Pictures
	k.st.Bytes += d.Bytes
	k.st.Dropped += d.Dropped
	k.st.Delay += d.Delay
	k.st.Busy += d.Busy
	if d.RTTs > 0 {
		k.st.RTT, k.st.RTTs = d.RTT, k.st.RTTs+d.RTTs
	}
	return k.c.Update(k.at, k.st)
}

// clear is a window of 15 pictures written at once with a 10 ms round trip.
var clear = wire.Stats{Pictures: 15, Bytes: 15 << 10, Delay: 15 * time.Millisecond, Busy: 15 * time.Millisecond, RTT: 10 * time.Millisecond, RTTs: 1}

func TestClearLinkStaysFull(t *testing.T) {
	k := newClock(t, 8*mbps)
	for range 80 {
		if k.window(clear) {
			t.Fatal("changed on a clear link")
		}
	}
	// One dropped picture of 15, as a keyframe on a fast link may cause, is
	// no congestion.
	if k.window(wire.Stats{Pictures: 14, Dropped: 1, Bytes: 14 << 10}) {
		t.Error("changed on a single drop")
	}
	if k.c.BitRate() != 8*mbps || k.c.Interval() != 0 || k.c.FPS() != 60 {
		t.Errorf("%d bps at %g fps, want full", k.c.BitRate(), k.c.FPS())
	}
}

// Drops lower the bit rate to its floor, a step per hold, then the frame
// rate; recovery raises the frame rate first, then the bit rate, a step per
// clear second.
func TestDropsLowerThenRecover(t *testing.T) {
	k := newClock(t, 8*mbps)
	k.window(clear)
	dropping := wire.Stats{Pictures: 5, Dropped: 10, Bytes: 5 << 10}
	if !k.window(dropping) {
		t.Fatal("drops did not lower the bit rate")
	}
	if got := k.c.BitRate(); got != int(8*mbps*decrease) {
		t.Errorf("bit rate %d after a decrease, want %d", got, int(8*mbps*decrease))
	}
	// The hold lets what the stream holds drain: two windows and the round
	// trip.
	if k.window(dropping) {
		t.Error("lowered again during the hold")
	}
	var rates []int
	var fps []float64
	for range 80 {
		if k.window(dropping) {
			rates = append(rates, k.c.BitRate())
			fps = append(fps, k.c.FPS())
		}
	}
	if k.c.BitRate() != int(8*mbps*floor) {
		t.Errorf("bit rate %d, want the floor %d", k.c.BitRate(), int(8*mbps*floor))
	}
	if k.c.FPS() != 5 || k.c.Interval() != 200*time.Millisecond {
		t.Errorf("%g fps every %v, want the least, 5", k.c.FPS(), k.c.Interval())
	}
	floorAt := slices.Index(rates, int(8*mbps*floor))
	if floorAt < 0 || slices.ContainsFunc(fps[:floorAt+1], func(f float64) bool { return f != 60 }) {
		t.Errorf("the frame rate fell before the bit rate's floor: rates %v at %v fps", rates, fps)
	}
	if !slices.IsSortedFunc(rates, func(a, b int) int { return b - a }) {
		t.Errorf("rates %v rose while congested", rates)
	}

	// Recovery: nothing for a clear second, then a step each second.
	var steps []string
	start := k.at
	for k.c.BitRate() < 8*mbps || k.c.Interval() > 0 {
		if k.window(clear) {
			steps = append(steps, k.at.Sub(start).String())
			if len(steps) == 1 && k.c.FPS() != 10 {
				t.Errorf("first step to %g fps at %d bps, want the frame rate first", k.c.FPS(), k.c.BitRate())
			}
			if k.c.Interval() > 0 && k.c.BitRate() != int(8*mbps*floor) {
				t.Errorf("bit rate %d rose before the frame rate recovered", k.c.BitRate())
			}
		}
		if k.at.Sub(start) > time.Minute {
			t.Fatalf("not recovered after a minute: %d bps at %g fps", k.c.BitRate(), k.c.FPS())
		}
	}
	if steps[0] != "1s" {
		t.Errorf("recovery began after %s, want a clear second", steps[0])
	}
	t.Logf("recovered in %s, steps at %v", k.at.Sub(start), steps)
}

// A busy stream's throughput sets the first decrease's target, so a link
// far slower than the bit rate is met in one step.
func TestThroughputSetsTheDecrease(t *testing.T) {
	k := newClock(t, 8*mbps)
	k.window(clear)
	// 1 Mbps for the whole window: 31250 bytes in 250 ms, each picture
	// waiting 100 ms.
	k.window(wire.Stats{Pictures: 10, Bytes: 31250, Delay: time.Second, Busy: 250 * time.Millisecond})
	if got, want := k.c.BitRate(), int(headroom*mbps); got != want {
		t.Errorf("bit rate %d, want %d, the link's rate with headroom", got, want)
	}
	// At 30 fps the encoder sends half its rate, so the same throughput
	// asks for twice the rate.
	k = newClock(t, 8*mbps)
	k.c.level = 1
	k.window(clear)
	k.window(wire.Stats{Pictures: 10, Bytes: 31250, Delay: time.Second, Busy: 250 * time.Millisecond})
	if got, want := k.c.BitRate(), int(2*headroom*mbps); got != want {
		t.Errorf("bit rate %d at 30 fps, want %d", got, want)
	}
	// At the floor, 500 kbps, a link of 120 kbps, 96 with headroom, goes
	// straight to 10 fps, where the encoder sends 83 kbps.
	k = newClock(t, 8*mbps)
	k.c.frac = floor
	k.window(clear)
	k.window(wire.Stats{Pictures: 1, Bytes: 3750, Delay: 200 * time.Millisecond, Busy: 250 * time.Millisecond})
	if k.c.FPS() != 10 || k.c.BitRate() != int(8*mbps*floor) {
		t.Errorf("%d bps at %g fps, want the floor at 10 fps", k.c.BitRate(), k.c.FPS())
	}
}

func TestRoundTripRise(t *testing.T) {
	k := newClock(t, 8*mbps)
	for range 8 {
		k.window(clear)
	}
	// Within the margin is no congestion.
	if k.window(wire.Stats{Pictures: 15, RTT: 45 * time.Millisecond, RTTs: 1}) {
		t.Error("a round trip within the margin lowered the bit rate")
	}
	if !k.window(wire.Stats{Pictures: 15, RTT: 200 * time.Millisecond, RTTs: 1}) {
		t.Fatal("a round trip far above the least did not lower the bit rate")
	}
	// A round trip without a fresh sample says nothing new, and the link
	// recovers.
	low := k.c.BitRate()
	for range 20 {
		k.window(wire.Stats{Pictures: 15})
		if k.c.BitRate() < low {
			t.Fatalf("lowered to %d on a stale round trip", k.c.BitRate())
		}
	}
	if k.c.BitRate() <= low {
		t.Errorf("bit rate %d did not recover from %d", k.c.BitRate(), low)
	}
	// A route that stays slower becomes the new normal once the old least
	// ages out.
	slow := wire.Stats{Pictures: 15, RTT: 300 * time.Millisecond, RTTs: 1}
	k = newClock(t, 8*mbps)
	k.window(clear)
	for range 80 {
		k.window(slow)
	}
	low = k.c.BitRate()
	for range 40 {
		k.window(slow)
	}
	if k.c.BitRate() <= low || k.c.BitRate() != 8*mbps {
		t.Errorf("bit rate %d after the slower route settled, from %d; want it recovered", k.c.BitRate(), low)
	}
}

// Without a bit rate to change, congestion lowers the frame rate at once.
func TestFrameRateAlone(t *testing.T) {
	k := newClock(t, 0)
	k.window(clear)
	if !k.window(wire.Stats{Pictures: 5, Dropped: 10}) {
		t.Fatal("drops changed nothing")
	}
	if k.c.BitRate() != 0 || k.c.FPS() != 30 {
		t.Errorf("%d bps at %g fps, want no bit rate and 30 fps", k.c.BitRate(), k.c.FPS())
	}
	// A new encoder that can change its rate keeps the share the link took.
	k = newClock(t, 8*mbps)
	k.window(clear)
	k.window(wire.Stats{Pictures: 5, Dropped: 10})
	k.c.SetMax(4 * mbps)
	if got := k.c.BitRate(); got != int(4*mbps*decrease) {
		t.Errorf("bit rate %d after a new encoder, want %d", got, int(4*mbps*decrease))
	}
}

// link is a stream slower than the encoder: a socket buffer of size bytes
// draining at rate bytes a second, behind the send queue's slot for one
// waiting picture.
type link struct {
	rate, size float64
	backlog    float64

	writing, waiting *picture
	broken           bool // a picture was dropped; until a keyframe, all are
	st               wire.Stats
	echoes           []echo // heartbeats on their way back
	// latency is each written picture's time from capture to its last byte
	// leaving the buffer.
	latency []sample
}

type picture struct {
	size, left float64
	key        bool
	queued     time.Duration
}

type echo struct{ at, rtt time.Duration }

type sample struct{ at, latency time.Duration }

const baseRTT = 20 * time.Millisecond

// step moves the link on by a millisecond at now.
func (l *link) step(now time.Duration) {
	l.backlog = max(0, l.backlog-l.rate/1000)
	if l.writing == nil {
		l.writing, l.waiting = l.waiting, nil
	}
	if p := l.writing; p != nil {
		n := min(p.left, l.size-l.backlog)
		p.left -= n
		l.backlog += n
		l.st.Bytes += uint64(n)
		l.st.Busy += time.Millisecond
		if p.left == 0 {
			l.st.Pictures++
			l.st.Delay += now - p.queued
			l.latency = append(l.latency, sample{now, now - p.queued + time.Duration(l.backlog/l.rate*float64(time.Second))})
			l.writing = nil
		}
	}
	for len(l.echoes) > 0 && l.echoes[0].at <= now {
		l.st.RTT, l.st.RTTs = l.echoes[0].rtt, l.st.RTTs+1
		l.echoes = l.echoes[1:]
	}
}

// beat sends a heartbeat at now, which waits behind the buffer.
func (l *link) beat(now time.Duration) {
	rtt := baseRTT + time.Duration(l.backlog/l.rate*float64(time.Second))
	l.echoes = append(l.echoes, echo{now + rtt, rtt})
}

// push queues a picture as the send queue does, reporting whether one was
// dropped.
func (l *link) push(p *picture) (dropped bool) {
	if l.waiting != nil {
		l.waiting, l.broken = nil, true
		l.st.Dropped++
		dropped = true
	}
	if l.broken && !p.key {
		l.st.Dropped++
		return true
	}
	l.waiting, l.broken = p, false
	return dropped
}

// simulate streams a screen changing at 60 fps through phases of link
// rates, as long as each lasts, and returns the link; adapt false keeps
// the full rate throughout.
func simulate(adapt bool, c *Controller, phases ...struct {
	rate float64
	time time.Duration
}) *link {
	const maxRate = 8 * mbps
	c.SetMax(maxRate)
	l := &link{rate: phases[0].rate, size: 256 << 10}
	var key bool = true
	var sent, now, end time.Duration
	sent = -time.Hour
	for _, ph := range phases {
		l.rate = ph.rate
		for end += ph.time; now < end; now += time.Millisecond {
			l.step(now)
			if now%(100*time.Millisecond) == 0 {
				l.beat(now)
			}
			if now%(time.Second/60) >= time.Millisecond || now-sent < c.Interval() {
				continue
			}
			bitRate := maxRate
			if adapt {
				c.Update(time.Unix(0, 0).Add(now), l.st)
				bitRate = c.BitRate()
			}
			size := float64(bitRate) / 8 / 60
			if key {
				size *= 4
			}
			if l.push(&picture{size: size, left: size, key: key, queued: now}) {
				key = true
			} else {
				key = false
			}
			sent = now
		}
	}
	return l
}

// between returns the latencies of pictures written from a to b, sorted,
// and the most time between two of them.
func (l *link) between(a, b time.Duration) (lat []time.Duration, gap time.Duration) {
	last := a
	for _, s := range l.latency {
		if s.at < a || s.at >= b {
			continue
		}
		lat = append(lat, s.latency)
		gap = max(gap, s.at-last)
		last = s.at
	}
	slices.Sort(lat)
	return lat, max(gap, b-last)
}

func pct(lat []time.Duration, p int) time.Duration {
	if len(lat) == 0 {
		return 0
	}
	return lat[(len(lat)-1)*p/100]
}

// TestThrottledLink streams through a link that drops from 16 Mbps to 1.2
// Mbps and back: latency stays bounded and pictures keep coming while it is
// slow, and the full rate returns after.
func TestThrottledLink(t *testing.T) {
	type phase = struct {
		rate float64
		time time.Duration
	}
	const fast, slow = 2_000_000, 150_000 // bytes a second
	phases := []phase{{fast, 5 * time.Second}, {slow, 20 * time.Second}, {fast, 25 * time.Second}}
	c := New(Config{})
	l := simulate(true, c, phases...)
	ms := func(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

	lat, gap := l.between(ms(1), ms(5))
	t.Logf("fast: %d pictures, median %v, 95th %v, longest gap %v", len(lat), pct(lat, 50), pct(lat, 95), gap)
	if pct(lat, 95) > 50*time.Millisecond || len(lat) < 230 {
		t.Errorf("on the fast link, %d pictures in 4 s with a 95th percentile of %v", len(lat), pct(lat, 95))
	}

	// The buffer the full rate filled drains first; then latency stays
	// bounded and the picture keeps moving.
	lat, gap = l.between(ms(10), ms(25))
	t.Logf("slow: %d pictures, median %v, 95th %v, longest gap %v", len(lat), pct(lat, 50), pct(lat, 95), gap)
	if p := pct(lat, 95); p > 250*time.Millisecond {
		t.Errorf("95th percentile latency %v on the slow link, want it bounded", p)
	}
	if gap > 500*time.Millisecond || len(lat) < 15*5 {
		t.Errorf("%d pictures in 15 s with gaps up to %v: the picture stalled", len(lat), gap)
	}

	if c.BitRate() != 8*mbps || c.Interval() != 0 {
		t.Errorf("%d bps at %g fps after the link recovered, want full", c.BitRate(), c.FPS())
	}
	lat, _ = l.between(ms(45), ms(50))
	if pct(lat, 95) > 50*time.Millisecond || len(lat) < 290 {
		t.Errorf("after recovery, %d pictures in 5 s with a 95th percentile of %v", len(lat), pct(lat, 95))
	}

	// Without adapting, the same link holds pictures for seconds.
	l = simulate(false, New(Config{}), phases...)
	lat, _ = l.between(ms(10), ms(25))
	t.Logf("slow without adapting: %d pictures, median %v, 95th %v", len(lat), pct(lat, 50), pct(lat, 95))
	if pct(lat, 50) < time.Second {
		t.Errorf("median latency %v without adapting; the simulated link is too fast to test", pct(lat, 50))
	}
}

// A sharp controller lowers the frame rate alone, and one that turns sharp on
// a busy link trades the bit rate it lowered for frames.
func TestSharpKeepsTheBitRate(t *testing.T) {
	dropping := wire.Stats{Pictures: 5, Dropped: 10, Bytes: 5 << 10}
	k := newClock(t, 8*mbps)
	k.c.SetSharp(true)
	for range 80 {
		k.window(dropping)
		if k.c.BitRate() != 8*mbps {
			t.Fatalf("bit rate %d while sharp, want full", k.c.BitRate())
		}
	}
	if k.c.FPS() != 5 {
		t.Errorf("%g fps on a link that stays full, want the least, 5", k.c.FPS())
	}
	for range 80 {
		k.window(clear)
	}
	if k.c.FPS() != 60 {
		t.Errorf("%g fps on a clear link, want 60", k.c.FPS())
	}

	k = newClock(t, 8*mbps)
	k.window(clear)
	k.window(dropping)
	if k.c.BitRate() == 8*mbps || k.c.FPS() != 60 {
		t.Fatalf("%d bps at %g fps, want a lower bit rate", k.c.BitRate(), k.c.FPS())
	}
	k.c.SetSharp(true)
	if k.c.BitRate() != 8*mbps || k.c.FPS() != 30 {
		t.Errorf("%d bps at %g fps once sharp, want full at 30", k.c.BitRate(), k.c.FPS())
	}
	k.c.SetSharp(false)
	for range 80 {
		k.window(dropping)
	}
	if k.c.BitRate() != int(8*mbps*floor) {
		t.Errorf("bit rate %d, want the floor once no longer sharp", k.c.BitRate())
	}
}

// A saving controller stays at a part of what a clear link would take, gives
// way to a busy one below that, and rises again once it no longer saves.
func TestSavingStaysLow(t *testing.T) {
	dropping := wire.Stats{Pictures: 5, Dropped: 10, Bytes: 5 << 10}
	low := int(8 * mbps * savingFrac)
	k := newClock(t, 8*mbps)
	k.c.SetSaving(true)
	for range 80 {
		k.window(clear)
	}
	if k.c.BitRate() != low || k.c.FPS() != 20 {
		t.Fatalf("%d bps at %g fps while saving, want %d at 20", k.c.BitRate(), k.c.FPS(), low)
	}
	for range 80 {
		k.window(dropping)
	}
	if k.c.BitRate() != int(8*mbps*floor) || k.c.FPS() != 5 {
		t.Errorf("%d bps at %g fps on a link that stays full, want the least of both", k.c.BitRate(), k.c.FPS())
	}
	for range 80 {
		k.window(clear)
	}
	if k.c.BitRate() != low || k.c.FPS() != 20 {
		t.Errorf("%d bps at %g fps on a clear link again, want %d at 20", k.c.BitRate(), k.c.FPS(), low)
	}
	k.c.SetSharp(true)
	if k.c.BitRate() != 8*mbps || k.c.FPS() != 10 {
		t.Errorf("%d bps at %g fps, saving and sharp, want full at 10", k.c.BitRate(), k.c.FPS())
	}
	k.c.SetSharp(false)
	if k.c.BitRate() != low {
		t.Errorf("%d bps once no longer sharp, want %d", k.c.BitRate(), low)
	}
	k.c.SetSaving(false)
	for range 80 {
		k.window(clear)
	}
	if k.c.BitRate() != 8*mbps || k.c.FPS() != 60 {
		t.Errorf("%d bps at %g fps once no longer saving, want all of it", k.c.BitRate(), k.c.FPS())
	}
}

func TestBaseMonotonicDequeParity(t *testing.T) {
	c := New(Config{})
	var ref []rttSample
	now := time.Unix(1_700_000_000, 0)
	rtts := []time.Duration{
		50 * time.Millisecond, 30 * time.Millisecond, 40 * time.Millisecond,
		10 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond,
		60 * time.Millisecond, 15 * time.Millisecond, 80 * time.Millisecond,
		20 * time.Millisecond, 5 * time.Millisecond, 90 * time.Millisecond,
	}
	for step := range 200 {
		if step%3 == 0 {
			now = now.Add(250 * time.Millisecond)
		} else {
			now = now.Add(2 * time.Second)
		}
		if step%5 != 0 {
			rtt := rtts[step%len(rtts)] + time.Duration((step*7)%19)*time.Millisecond
			c.pushRTT(now, rtt)
			ref = append(ref, rttSample{now, rtt})
		}
		got, gotOK := c.base(now)
		// Naive reference sliding-window minimum.
		var want time.Duration
		wantOK := false
		for _, s := range ref {
			if now.Sub(s.at) <= rttBase {
				if !wantOK || s.rtt < want {
					want, wantOK = s.rtt, true
				}
			}
		}
		if got != want || gotOK != wantOK {
			t.Fatalf("step %d: got (%v, %v), want (%v, %v)", step, got, gotOK, want, wantOK)
		}
	}
	// Expire everything past rttBase.
	now = now.Add(rttBase + time.Second)
	if got, ok := c.base(now); ok || got != 0 {
		t.Fatalf("after full expiry: got (%v, %v), want (0, false)", got, ok)
	}
}
