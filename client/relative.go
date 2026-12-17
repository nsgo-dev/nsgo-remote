package client

import (
	"math"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

// relativeGrace is how long after its buttons come up a press may still
// start relative mode, for a click shorter than the cursor's report of
// being hidden takes to arrive.
const relativeGrace = 500 * time.Millisecond

// relativePointer decides when View moves the server's pointer by deltas,
// as a mouse does, instead of placing it. A game that turns its camera
// hides the cursor and warps it back after every move, so a placed pointer
// reads as a jump from where it was warped to. A press arms it; a report
// after the press that the server's cursor is hidden starts it, while a
// button is held or just after, so a cursor an app hid for typing never
// takes the pointer on a click. It lasts until the cursor shows again, the
// view loses the focus or the lock, or the session ends.
type relativePointer struct {
	locked bool
	armed  bool
	// armSeq is the cursor's sequence at the press; only later reports
	// can say the press hid it.
	armSeq     uint64
	releasedAt time.Time
	// fracX and fracY are the fractions of a pixel deltas left.
	fracX, fracY float64
}

// press arms relative mode as a button goes down at the cursor's seq.
func (r *relativePointer) press(seq uint64) {
	if r.locked {
		return
	}
	r.armed, r.armSeq, r.releasedAt = true, seq, time.Time{}
}

// shouldLock reports whether relative mode starts at now, a frame's time,
// disarming it once its buttons have been up for relativeGrace.
func (r *relativePointer) shouldLock(now time.Time, c cursorSnapshot, held bool, available bool) bool {
	if r.locked || !r.armed {
		return false
	}
	if !held {
		if r.releasedAt.IsZero() {
			r.releasedAt = now
		}
		if now.Sub(r.releasedAt) > relativeGrace {
			r.armed = false
			return false
		}
	}
	return available && c.hidden && c.seq > r.armSeq
}

// lock starts relative mode.
func (r *relativePointer) lock() {
	r.locked, r.armed, r.fracX, r.fracY = true, false, 0, 0
}

// unlock ends relative mode, and disarms it so only a new press starts it.
func (r *relativePointer) unlock() {
	r.locked, r.armed = false, false
}

// delta turns platform motion into whole pixels of a picture of picW
// pixels placed pic.Size.Width points wide, keeping the fractions for the
// next. unitsPerPoint is the platform's motion units in a point.
func (r *relativePointer) delta(dx, dy float64, pic core.Bounds, picW, picH int, unitsPerPoint float64) (int, int) {
	if pic.Size.Width <= 0 || pic.Size.Height <= 0 || picW <= 0 || picH <= 0 {
		return 0, 0
	}
	if unitsPerPoint <= 0 {
		unitsPerPoint = 1
	}
	r.fracX += dx / unitsPerPoint * float64(picW) / float64(pic.Size.Width)
	r.fracY += dy / unitsPerPoint * float64(picH) / float64(pic.Size.Height)
	x, y := math.Trunc(r.fracX), math.Trunc(r.fracY)
	r.fracX -= x
	r.fracY -= y
	return int(x), int(y)
}

// motionUnitsPerPoint is how many of OnPointerDelta's units make a point:
// Windows reports raw mouse counts, which move its cursor about a pixel
// each, while the other systems report points.
func motionUnitsPerPoint(os core.OS, pixelRatio float64) float64 {
	if os == core.OSWindows && pixelRatio > 0 {
		return pixelRatio
	}
	return 1
}
