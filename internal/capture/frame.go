package capture

import (
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
)

// Frame is a captured display picture in BGRA or NV12, passed from a
// Capturer to the encoder. Call Done once the pixel data is no longer read
// so the capturer can release or reuse its backing storage. Call Retain before
// handing the same frame to another consumer that will also call Done.
type Frame struct {
	codec.Frame
	CapturedAt time.Time
	release    func()
	refs       atomic.Int32
}

// NewFrame returns a Frame wrapping raw pixels with an optional release
// callback invoked at most once when the last reference calls Done.
func NewFrame(frame codec.Frame, at time.Time, release func()) *Frame {
	f := &Frame{
		Frame:      frame,
		CapturedAt: at,
		release:    release,
	}
	f.refs.Store(1)
	return f
}

func (f *Frame) Size() (int, int) { return f.Width, f.Height }
func (f *Frame) Time() time.Time  { return f.CapturedAt }

// Retain increments the frame's reference count so another consumer can read
// its pixels and call Done independently.
func (f *Frame) Retain() {
	if f == nil || f.release == nil {
		return
	}
	for {
		n := f.refs.Load()
		if n <= 0 {
			return
		}
		if f.refs.CompareAndSwap(n, n+1) {
			return
		}
	}
}

// claim marks an unshared frame as released without invoking its release
// callback, for capturers reclaiming a frame they have not handed out yet.
func (f *Frame) claim() bool {
	return f != nil && f.refs.CompareAndSwap(1, 0)
}

// Done decrements the frame's reference count and releases its backing storage
// when the last reference is done. Extra calls are a no-op.
func (f *Frame) Done() {
	if f == nil || f.release == nil {
		return
	}
	for {
		n := f.refs.Load()
		if n <= 0 {
			return
		}
		if f.refs.CompareAndSwap(n, n-1) {
			if n == 1 {
				f.release()
			}
			return
		}
	}
}
