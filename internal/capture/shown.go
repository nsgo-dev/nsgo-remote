package capture

import (
	"context"
	"errors"
	"image"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// Open returns a capturer of display id, the primary one for "". lead says
// it is the first of the displays shown, which alone may use what only one
// capturer can, such as macOS's locked-screen bridge.
type Open func(id string, lead bool) (server.Capturer, error)

// Shown captures what a selector shows: one display through a capturer of
// its own, or every display, each through its own, drawn into one picture
// at its place. It opens them as the selection changes, and again when the
// displays do while all are shown.
type Shown struct {
	sel  *display.Selector
	open Open

	mu   sync.Mutex
	auth server.AuthRequester

	shown string
	one   server.Capturer
	all   *composite

	watchParent  context.Context
	watchChanged <-chan struct{}
	watchCtx     context.Context
	watchCancel  context.CancelFunc
}

var _ server.AuthAware = (*Shown)(nil)

// NewShown returns the capturer of what sel shows, through capturers open
// makes.
func NewShown(sel *display.Selector, open Open) *Shown {
	return &Shown{sel: sel, open: open}
}

// SetAuthRequester passes the session's credential requester to the
// capturers that take one.
func (c *Shown) SetAuthRequester(fn server.AuthRequester) {
	c.mu.Lock()
	c.auth = fn
	one, all := c.one, c.all
	c.mu.Unlock()
	if a, ok := one.(server.AuthAware); ok {
		a.SetAuthRequester(fn)
	}
	if all != nil {
		for _, s := range all.slots {
			if a, ok := s.capturer.(server.AuthAware); ok {
				a.SetAuthRequester(fn)
			}
		}
	}
}

// Still reports whether the screen still shows the last picture, as far as
// the capturers open can say.
func (c *Shown) Still() bool {
	c.mu.Lock()
	one, all := c.one, c.all
	c.mu.Unlock()
	still := func(cp server.Capturer) bool {
		s, ok := cp.(interface{ Still() bool })
		return !ok || s.Still()
	}
	if all != nil {
		for _, s := range all.slots {
			if !still(s.capturer) {
				return false
			}
		}
	}
	return one == nil || still(one)
}

func (c *Shown) opened(cp server.Capturer) server.Capturer {
	c.mu.Lock()
	fn := c.auth
	c.mu.Unlock()
	if a, ok := cp.(server.AuthAware); ok && fn != nil {
		a.SetAuthRequester(fn)
	}
	return cp
}

func (c *Shown) watchContext(ctx context.Context, changed <-chan struct{}) context.Context {
	if c.watchCtx != nil && c.watchParent == ctx && c.watchChanged == changed && c.watchCtx.Err() == nil {
		return c.watchCtx
	}
	c.stopWatch()
	next, cancel := context.WithCancel(ctx)
	c.watchParent = ctx
	c.watchChanged = changed
	c.watchCtx = next
	c.watchCancel = cancel
	go func() {
		select {
		case <-changed:
			cancel()
		case <-next.Done():
		}
	}()
	return next
}

func (c *Shown) stopWatch() {
	if c.watchCancel != nil {
		c.watchCancel()
		c.watchCancel = nil
		c.watchCtx = nil
		c.watchParent = nil
		c.watchChanged = nil
	}
}

// Next returns the next picture of what the selector shows, waiting until
// it changes or ctx is done, when it stops every capturer.
func (c *Shown) Next(ctx context.Context) (server.Frame, error) {
	for {
		id, changed := c.sel.Shown()
		if id != c.shown || (c.one == nil && c.all == nil) {
			c.close()
			c.shown = id
			if err := c.start(); err != nil {
				return nil, err
			}
		}
		next := c.watchContext(ctx, changed)
		var f server.Frame
		var err error
		if c.one != nil {
			f, err = c.one.Next(next)
		} else {
			f, err = c.all.next(next, c.sel)
		}
		if err == nil {
			return f, nil
		}
		c.stopWatch()
		if ctx.Err() != nil {
			c.close()
			return nil, ctx.Err()
		}
		select {
		case <-changed:
			continue // the selection changed: open what it shows now
		default:
		}
		if errors.Is(err, errRelayout) {
			c.close()
			continue
		}
		c.close()
		return nil, err
	}
}

func (c *Shown) start() error {
	if c.shown != display.AllDisplays {
		cp, err := c.open(c.shown, true)
		if err != nil {
			return err
		}
		cp = c.opened(cp)
		c.mu.Lock()
		c.one = cp
		c.mu.Unlock()
		return nil
	}
	t, err := c.sel.Target()
	if err != nil {
		return err
	}
	all, err := newComposite(t, func(id string, lead bool) (server.Capturer, error) {
		cp, err := c.open(id, lead)
		if err != nil {
			return nil, err
		}
		return c.opened(cp), nil
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.all = all
	c.mu.Unlock()
	return nil
}

// close stops the capturers open: each stops as a Next of a done context
// returns.
func (c *Shown) close() {
	c.stopWatch()
	c.mu.Lock()
	one, all := c.one, c.all
	c.one, c.all = nil, nil
	c.mu.Unlock()
	if one != nil {
		stopCapturer(one)
	}
	if all != nil {
		all.close()
	}
}

var done = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

// stopCapturer stops c, which stops its stream as Next sees a done context.
func stopCapturer(c server.Capturer) {
	if f, err := c.Next(done); err == nil {
		release(f)
	}
}

func release(f server.Frame) {
	if d, ok := f.(interface{ Done() }); ok {
		d.Done()
	}
}

// errRelayout reports that the displays changed while all are shown, so
// their capturers open again at their new places.
var errRelayout = errors.New("capture: the displays changed")

// relayoutEvery is how often a composite checks the displays for a change.
const relayoutEvery = time.Second

// composite captures every display through a capturer of its own, each in
// a goroutine, and draws the newest frame of each at its place in one
// picture.
type composite struct {
	target  display.Target
	slots   []*slot
	cancel  context.CancelFunc
	workers sync.WaitGroup
	wake    chan struct{}
	checked time.Time
	timer   *time.Timer

	canvas *canvas
}

// slot is one display's capturer and its newest frame not yet drawn.
type slot struct {
	capturer server.Capturer
	place    display.Placed

	mu     sync.Mutex
	latest server.Frame
	err    error
}

func newComposite(t display.Target, open Open) (*composite, error) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &composite{target: t, cancel: cancel, wake: make(chan struct{}, 1), checked: time.Now()}
	for i, p := range t.Shown {
		cp, err := open(p.ID, i == 0)
		if err != nil {
			c.close()
			return nil, err
		}
		s := &slot{capturer: cp, place: p}
		c.slots = append(c.slots, s)
		c.workers.Go(func() { c.capture(ctx, s) })
	}
	return c, nil
}

// capture keeps s's newest frame until ctx is done.
func (c *composite) capture(ctx context.Context, s *slot) {
	for {
		f, err := s.capturer.Next(ctx)
		s.mu.Lock()
		if err == nil {
			if s.latest != nil {
				release(s.latest)
			}
			s.latest = f
		} else if ctx.Err() == nil {
			s.err = err
		}
		s.mu.Unlock()
		select {
		case c.wake <- struct{}{}:
		default:
		}
		if err != nil {
			return
		}
	}
}

// next draws the frames that came since the last picture and returns the
// picture, waiting for one when none came. A display whose capturer failed
// fails it, as one display's capture fails a session.
func (c *composite) next(ctx context.Context, sel *display.Selector) (server.Frame, error) {
	for {
		if time.Since(c.checked) >= relayoutEvery {
			c.checked = time.Now()
			if t, err := sel.Target(); err == nil && !t.Same(c.target) {
				return nil, errRelayout
			}
		}
		drew := false
		var newest time.Time
		for _, s := range c.slots {
			s.mu.Lock()
			f, err := s.latest, s.err
			s.latest = nil
			s.mu.Unlock()
			if err != nil {
				return nil, err
			}
			if f == nil {
				continue
			}
			c.draw(s.place, f)
			if f.Time().After(newest) {
				newest = f.Time()
			}
			release(f)
			drew = true
		}
		if drew {
			return c.canvas.frame(newest), nil
		}
		if c.timer == nil {
			c.timer = time.NewTimer(relayoutEvery)
		} else {
			c.timer.Reset(relayoutEvery)
		}
		select {
		case <-c.wake:
		case <-c.timer.C:
		case <-ctx.Done():
			c.timer.Stop()
			return nil, ctx.Err()
		}
		c.timer.Stop()
	}
}

// draw draws f at p's place, in the canvas's format: the first frame's.
func (c *composite) draw(p display.Placed, f server.Frame) {
	cf, ok := f.(*Frame)
	if !ok {
		return
	}
	if c.canvas == nil {
		c.canvas = newCanvas(cf.Format, c.target.Width, c.target.Height)
	}
	c.canvas.draw(cf.Frame, p.Place)
}

func (c *composite) close() {
	c.cancel()
	c.workers.Wait()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	for _, s := range c.slots {
		stopCapturer(s.capturer)
		if s.latest != nil {
			release(s.latest)
			s.latest = nil
		}
	}
}

// canvas is the picture of every display, in BGRA or NV12. The frame it
// hands out reads it in place, and a frame still held as the next is drawn
// leaves it to the frame and draws on a copy, so nobody sees half a picture.
// The server holds each frame until the next, so two buffers take turns.
type canvas struct {
	codec.Frame
	mu   sync.Mutex
	held *byte // the pixels of the frame handed out and not yet done
	// spare and spareUV are the planes of a frame that is done, for the next
	// copy.
	spare, spareUV []byte
}

func fillByte(b []byte, v byte) {
	if len(b) == 0 {
		return
	}
	b[0] = v
	for n := 1; n < len(b); n *= 2 {
		copy(b[n:], b[:n])
	}
}

func newCanvas(format codec.PixelFormat, w, h int) *canvas {
	c := &canvas{Frame: codec.Frame{Format: format, Width: w, Height: h}}
	if format == codec.NV12 {
		c.Stride, c.UVStride = w, w
		c.Data, c.UV = make([]byte, w*h), make([]byte, w*h/2)
		fillByte(c.Data, 16) // black in video range
		fillByte(c.UV, 128)
	} else {
		c.Stride = w * 4
		c.Data = make([]byte, w*h*4)
	}
	return c
}

func (c *canvas) draw(src codec.Frame, place image.Rectangle) {
	c.mu.Lock()
	if c.held == &c.Data[0] {
		data, uv := append(c.spare[:0], c.Data...), append(c.spareUV[:0], c.UV...)
		c.Data, c.UV = data, uv
		c.spare, c.spareUV = nil, nil
	}
	c.mu.Unlock()
	drawFrame(&c.Frame, src, place)
}

func (c *canvas) frame(at time.Time) *Frame {
	c.mu.Lock()
	data, uv := c.Data, c.UV
	pixels := &data[0]
	c.held = pixels
	c.mu.Unlock()
	return NewFrame(c.Frame, at, func() {
		c.mu.Lock()
		if c.held == pixels {
			c.held = nil
		}
		if pixels != &c.Data[0] {
			c.spare, c.spareUV = data, uv
		}
		c.mu.Unlock()
	})
}
