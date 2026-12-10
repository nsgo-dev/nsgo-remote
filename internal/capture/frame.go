package capture

import (
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
)

// Frame is a captured display picture in BGRA or NV12, passed from a
// Capturer to the encoder. Call Done once the pixel data is no longer read
// so the capturer can release or reuse its backing storage.
type Frame struct {
	codec.Frame
	CapturedAt time.Time
	release    func()
	released   atomic.Bool
}

// NewFrame returns a Frame wrapping raw pixels with an optional release
// callback invoked at most once by Done.
func NewFrame(frame codec.Frame, at time.Time, release func()) *Frame {
	return &Frame{
		Frame:      frame,
		CapturedAt: at,
		release:    release,
	}
}

func (f *Frame) Size() (int, int) { return f.Width, f.Height }
func (f *Frame) Time() time.Time  { return f.CapturedAt }

// Done releases the frame's backing storage if it has a release callback.
// Calling Done more than once is a no-op.
func (f *Frame) Done() {
	if f != nil && f.release != nil && f.released.CompareAndSwap(false, true) {
		f.release()
	}
}
