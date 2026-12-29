// Package adapt follows the link with the picture's bit rate and frame rate.
//
// A Controller reads a connection's counters a window at a time. A window
// in which frames were dropped, pictures waited too long to be written or a
// fresh round trip rose well above the recent least is congested: the
// controller lowers the bit rate, toward what the link carried when the
// stream was busy, and once the bit rate is at its floor or cannot change,
// the frame rate. After a decrease it waits two windows for the change to
// reach the stream, but no longer: a stream whose buffers filled drains only
// while the picture sends well below the link's rate, so it keeps lowering
// while they stay full. Once the link has stayed clear for a while, it
// raises the frame rate back a step at a time, then the bit rate. A sharp
// controller lowers the frame rate alone. A saving one stays below a part of
// both, whatever the link carries.
package adapt

import (
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// Config tunes a Controller; zero fields take the defaults.
type Config struct {
	// FPS is the encoder's nominal frame rate, which its bit rate is spread
	// over: 60.
	FPS int
	// Window is how much of the link each decision reads: 250 ms.
	Window time.Duration
	// Recover is how long the link stays clear before each step up: 1 s.
	Recover time.Duration
}

const (
	// floor is the least fraction of the encoder's bit rate the controller
	// sets.
	floor = 1.0 / 16
	// decrease and increase scale the bit rate on each step.
	decrease = 0.7
	increase = 1.3
	// headroom is the share of the measured throughput a decrease aims for.
	headroom = 0.8
	// delayLimit is the mean time pictures may take from the queue to the
	// stream before a window counts as congested.
	delayLimit = 50 * time.Millisecond
	// rttMargin is how far above the recent least round trip a fresh one may
	// go before a window counts as congested; half the least counts too.
	rttMargin = 40 * time.Millisecond
	// rttBase is how long a round trip counts toward the recent least, so a
	// route that grows slower becomes the new normal.
	rttBase = 10 * time.Second

	// savingFrac is the most of the encoder's bit rate a saving controller
	// sets and savingLevel its highest frame rate, 20 of 60, which together
	// send about a ninth. One that is sharp too keeps the bit rate and goes
	// no higher than savingSharpLevel, 10 of 60.
	savingFrac       = 0.35
	savingLevel      = 2
	savingSharpLevel = 4
)

// divisors divide the nominal frame rate at each level of the cap: at 60
// fps, uncapped, 30, 20, 15, 10 and 5.
var divisors = []int{1, 2, 3, 4, 6, 12}

type rttSample struct {
	at  time.Time
	rtt time.Duration
}

// Controller decides the bit rate and frame rate for a link. It is not safe
// for concurrent use.
type Controller struct {
	cfg Config
	// max is the encoder's bit rate, the most the controller sets, or zero
	// when it cannot change; frac is the share of it to set.
	max  int
	frac float64
	// level indexes divisors.
	level int
	// sharp keeps frac at 1.
	sharp bool
	// saving keeps frac and level within most and least.
	saving bool

	started  bool
	last     wire.Stats // the counters as the window began
	windowAt time.Time
	// worst is the highest fresh round trip in the window, rtts a monotonic
	// queue of recent round trips for O(1) sliding-window minimum, and
	// lastRTTs the counter that tells a fresh one.
	worst    time.Duration
	rtts     []rttSample
	rttHead  int
	lastRTTs uint64

	holdUntil  time.Time // no decrease before
	clearSince time.Time // the end of the last congested window
	changedAt  time.Time
}

// New returns a controller at full bit rate and frame rate.
func New(cfg Config) *Controller {
	if cfg.FPS <= 0 {
		cfg.FPS = 60
	}
	if cfg.Window <= 0 {
		cfg.Window = 250 * time.Millisecond
	}
	if cfg.Recover <= 0 {
		cfg.Recover = time.Second
	}
	return &Controller{cfg: cfg, frac: 1}
}

// SetMax sets the encoder's bit rate, the most the controller sets, keeping
// the share of it the link took; zero says the bit rate cannot change, so
// congestion lowers the frame rate alone.
func (c *Controller) SetMax(bps int) { c.max = max(bps, 0) }

// SetSharp makes congestion lower the frame rate alone, so each picture stays
// as sharp as on a clear link, or both again. A bit rate already lowered goes
// back up at once, and the frame rate down to where the stream sends no more
// than it did.
func (c *Controller) SetSharp(on bool) {
	if c.sharp == on {
		return
	}
	// Only the link's limit is worth keeping: that of saving has its own frame
	// rate for a sharp picture.
	limited, sent := c.frac < c.most(), c.sends(c.level)
	c.sharp = on
	if on {
		c.frac = 1
		for limited && c.level < len(divisors)-1 && c.sends(c.level) > sent {
			c.level++
		}
	}
	c.bound()
}

// SetSaving keeps the stream at a part of the bit rate and frame rate also
// while the link is clear, or lets it rise again as the link allows.
func (c *Controller) SetSaving(on bool) {
	c.saving = on
	c.bound()
}

// most and least bound frac from above and level from below.
func (c *Controller) most() float64 {
	if c.saving && !c.sharp {
		return savingFrac
	}
	return 1
}

func (c *Controller) least() int {
	switch {
	case !c.saving:
		return 0
	case c.sharp:
		return savingSharpLevel
	}
	return savingLevel
}

func (c *Controller) bound() {
	c.frac = min(c.frac, c.most())
	c.level = max(c.level, c.least())
}

// BitRate is the bit rate to set, in bits per second, or zero when it
// cannot change.
func (c *Controller) BitRate() int { return int(float64(c.max) * c.frac) }

// FPS is the frame rate the picture is capped at.
func (c *Controller) FPS() float64 {
	return float64(c.cfg.FPS) / float64(divisors[c.level])
}

// Interval is the least time between pictures, or zero while uncapped.
func (c *Controller) Interval() time.Duration {
	if c.level == 0 {
		return 0
	}
	return time.Second * time.Duration(divisors[c.level]) / time.Duration(c.cfg.FPS)
}

// Update reads the connection's counters st at now and reports whether the
// bit rate or frame rate changed.
func (c *Controller) Update(now time.Time, st wire.Stats) (changed bool) {
	if !c.started {
		c.started = true
		c.last, c.windowAt, c.clearSince, c.changedAt = st, now, now, now
		c.lastRTTs = st.RTTs
		return false
	}
	if st.RTTs != c.lastRTTs {
		c.lastRTTs = st.RTTs
		c.worst = max(c.worst, st.RTT)
		c.pushRTT(now, st.RTT)
	}
	if now.Sub(c.windowAt) < c.cfg.Window {
		return false
	}
	d := delta(st, c.last)
	window := now.Sub(c.windowAt)
	c.last, c.windowAt = st, now
	worst := c.worst
	c.worst = 0
	base, ok := c.base(now)
	if !ok {
		base = worst
	}

	if c.congested(d, worst, base) {
		c.clearSince = now
		if now.Before(c.holdUntil) {
			return false
		}
		if !c.lower(d, window) {
			return false
		}
		c.changedAt = now
		// Let the change reach the stream before judging again.
		c.holdUntil = now.Add(2 * c.cfg.Window)
		return true
	}
	if now.Sub(c.clearSince) < c.cfg.Recover || now.Sub(c.changedAt) < c.cfg.Recover {
		return false
	}
	switch {
	case c.level > c.least():
		c.level--
	case c.max > 0 && c.frac < c.most():
		c.frac = min(c.most(), c.frac*increase)
	default:
		return false
	}
	c.changedAt = now
	return true
}

// congested reports whether a window's counters d, with worst its highest
// fresh round trip or zero and base the recent least, show the link falling
// behind.
func (c *Controller) congested(d wire.Stats, worst, base time.Duration) bool {
	sent := d.Pictures + d.Dropped
	switch {
	case d.Dropped > 0 && d.Dropped*8 >= sent:
		return true
	case d.Pictures > 0 && d.Delay/time.Duration(d.Pictures) > delayLimit:
		return true
	case worst > base+max(rttMargin, base/2):
		return true
	}
	return false
}

// lower steps the bit rate down, or the frame rate once the bit rate is at
// its floor or cannot change, and reports whether either changed.
func (c *Controller) lower(d wire.Stats, window time.Duration) bool {
	// A stream busy writing pictures for most of the window wrote at the
	// link's pace, so its throughput says what the link carries now.
	var want float64
	if d.Bytes > 0 && d.Busy >= window/2 {
		want = headroom * float64(d.Bytes) * 8 / d.Busy.Seconds()
	}
	if c.max > 0 && c.frac > floor && !c.sharp {
		target := c.frac * decrease
		if want > 0 {
			target = min(target, want*float64(divisors[c.level])/float64(c.max))
		}
		c.frac = max(floor, target)
		return true
	}
	if c.level == len(divisors)-1 {
		return false
	}
	c.level++
	// Go straight to the cap at which the floor's rate fits the link.
	for want > 0 && c.max > 0 && c.level < len(divisors)-1 && c.sends(c.level) > want {
		c.level++
	}
	return true
}

// sends is the bit rate the encoder sends at the cap of level: it spreads
// its own over the nominal frame rate.
func (c *Controller) sends(level int) float64 {
	return float64(c.max) * c.frac / float64(divisors[level])
}

// pushRTT adds a fresh round-trip sample to the monotonic increasing queue
// used by base for O(1) sliding-window minimum queries.
func (c *Controller) pushRTT(now time.Time, rtt time.Duration) {
	for len(c.rtts) > c.rttHead && c.rtts[len(c.rtts)-1].rtt >= rtt {
		c.rtts = c.rtts[:len(c.rtts)-1]
	}
	if c.rttHead > 0 && c.rttHead == len(c.rtts) {
		c.rtts = c.rtts[:0]
		c.rttHead = 0
	} else if c.rttHead > 0 && len(c.rtts) == cap(c.rtts) {
		n := copy(c.rtts, c.rtts[c.rttHead:])
		c.rtts = c.rtts[:n]
		c.rttHead = 0
	}
	c.rtts = append(c.rtts, rttSample{now, rtt})
}

// base returns the least round trip of the recent ones, dropping those too
// old to count; ok is false without any.
func (c *Controller) base(now time.Time) (least time.Duration, ok bool) {
	for c.rttHead < len(c.rtts) && now.Sub(c.rtts[c.rttHead].at) > rttBase {
		c.rttHead++
	}
	if c.rttHead == len(c.rtts) {
		c.rtts = c.rtts[:0]
		c.rttHead = 0
		return 0, false
	}
	return c.rtts[c.rttHead].rtt, true
}

// delta is the counters of a window, from a at its start to b at its end.
func delta(b, a wire.Stats) wire.Stats {
	return wire.Stats{
		RTT:      b.RTT,
		RTTs:     b.RTTs - a.RTTs,
		Pictures: b.Pictures - a.Pictures,
		Bytes:    b.Bytes - a.Bytes,
		Dropped:  b.Dropped - a.Dropped,
		Delay:    b.Delay - a.Delay,
		Busy:     b.Busy - a.Busy,
	}
}
