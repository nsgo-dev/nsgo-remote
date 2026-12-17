//go:build linux && !android

package capture

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/wayland"
	"github.com/oneo-me/nsgo-remote/server"
)

// Requests and events of wlr-screencopy, by opcode.
const (
	screencopyCaptureOutput = 0

	scFrameCopy           = 0
	scFrameDestroy        = 1
	scFrameCopyWithDamage = 2
	scFrameBuffer         = 0
	scFrameFlags          = 1
	scFrameReady          = 2
	scFrameFailed         = 3
	scFrameBufferDone     = 6

	scFlagYInvert = 1
)

const (
	// slots is how many buffers a stream keeps: one the encoder reads, the
	// newest frame waiting for it and one the compositor copies into.
	slots = 3
	// minFrameInterval is just under a 60 Hz display's frame, so each of
	// its frames passes while faster displays are held near 60 fps.
	minFrameInterval = 15 * time.Millisecond
	// retryDelay is how long a stream waits to capture again after the
	// compositor failed a capture, and maxFailures how many failures in a
	// row end it.
	retryDelay  = 50 * time.Millisecond
	maxFailures = 40
	// constraintsWait is how long a capture the buffer's constraints failed
	// waits for the new ones before trying the current ones again.
	constraintsWait = 500 * time.Millisecond
	// maxRestarts is how many times in a row Next opens a stream again after
	// the compositor stopped one, as for an output it reconfigured.
	maxRestarts = 3
)

// formats are the wl_shm formats a stream takes, best first: those lying in
// memory as BGRA, which the encoder takes as they are, then RGBA, whose red
// and blue it swaps.
var formats = []uint32{wayland.FormatXRGB8888, wayland.FormatARGB8888, wayland.FormatXBGR8888, wayland.FormatABGR8888}

var errStopped = errors.New("capture: the compositor stopped the capture")

// wlCapturer captures the primary output on a Wayland connection of each
// session's own, so a session starts from the compositor's current state
// and its first frame comes at once: through ext-image-copy-capture where
// the compositor offers it, else wlr-screencopy.
type wlCapturer struct {
	// paintCursor paints the cursor into the picture, for a compositor that
	// cannot report it apart.
	paintCursor bool
	// screencopy uses wlr-screencopy even where ext-image-copy-capture is
	// offered.
	screencopy bool
	// output is the name of the output captured, the primary one for "".
	output  string
	connect func() (*wayland.Conn, error)

	s *stream
}

// New returns the capturer of this Wayland session's primary output, the
// one at the layout's origin. paintCursor paints the cursor into the
// picture, for a server that cannot send it apart.
func New(paintCursor bool) (server.Capturer, error) {
	c := &wlCapturer{paintCursor: paintCursor, connect: wayland.Connect}
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := protocols(conn, false); err != nil {
		return nil, err
	}
	return c, nil
}

// NewDisplay returns the capturer of output name, the primary one for "", as
// New does.
func NewDisplay(paintCursor bool, name string) (server.Capturer, error) {
	c, err := New(paintCursor)
	if err != nil {
		return nil, err
	}
	c.(*wlCapturer).output = name
	return c, nil
}

// globals are the globals a stream binds.
type globals struct {
	shm, screencopy, sources, copier wayland.Global
	ext                              bool
}

func protocols(conn *wayland.Conn, screencopy bool) (globals, error) {
	var g globals
	var ok bool
	if g.shm, ok = conn.Find("wl_shm"); !ok {
		return g, errors.New("capture: the compositor offers no wl_shm")
	}
	g.sources, ok = conn.Find("ext_output_image_capture_source_manager_v1")
	g.copier, g.ext = conn.Find("ext_image_copy_capture_manager_v1")
	g.ext = g.ext && ok && !screencopy
	g.screencopy, ok = conn.Find("zwlr_screencopy_manager_v1")
	if !g.ext && !ok {
		return g, errors.New("capture: the compositor offers neither ext_image_copy_capture_manager_v1 nor zwlr_screencopy_manager_v1; capture needs a wlroots compositor such as Hyprland or Sway")
	}
	return g, nil
}

// Next returns the newest frame since the last, once the screen changes,
// at most about 60 a second. It opens a stream on the first call of a
// session, again when the compositor stops it, and closes it once ctx is
// done.
func (c *wlCapturer) Next(ctx context.Context) (server.Frame, error) {
	for restarts := 0; ; restarts++ {
		if err := ctx.Err(); err != nil {
			c.stop()
			return nil, err
		}
		if c.s == nil {
			s, err := c.open()
			if err != nil {
				return nil, err
			}
			c.s = s
		}
		f, err := c.s.next(ctx)
		if err == nil {
			return f, nil
		}
		c.stop()
		if ctx.Err() != nil || !errors.Is(err, errStopped) || restarts == maxRestarts {
			return nil, err
		}
	}
}

func (c *wlCapturer) stop() {
	if c.s != nil {
		c.s.close()
		c.s = nil
	}
}

// stream captures one output into a few shared-memory buffers, keeping a
// capture going while a buffer is free and the newest frame for Next.
type stream struct {
	conn        *wayland.Conn
	shm         uint32
	output      uint32
	paintCursor bool

	// session is ext-image-copy-capture's, nil with wlr-screencopy's
	// screencopy manager.
	session    *wayland.CopySession
	source     uint32
	screencopy uint32
	scVersion  uint32

	wake chan struct{}

	mu sync.Mutex
	// free are buffers to copy into; held counts the frames Next returned
	// or holds as newest, and inflight is the buffer a capture copies into.
	free     []*wayland.Buffer
	held     int
	inflight *wayland.Buffer
	busy     bool
	newest   *Frame
	// newestBuf is the buffer of newest.
	newestBuf *wayland.Buffer
	last      time.Time
	// first is whether no capture has succeeded yet, which wlr-screencopy
	// copies at once rather than waiting for damage.
	first bool
	// waitGen is the constraints a capture failed with, which captures wait
	// to change.
	waitGen  int
	failures int
	err      error
	closed   bool
}

func (c *wlCapturer) open() (*stream, error) {
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	g, err := protocols(conn, c.screencopy)
	if err != nil {
		conn.Close()
		return nil, err
	}
	s := &stream{conn: conn, paintCursor: c.paintCursor, wake: make(chan struct{}, 1), first: true}
	s.shm, _ = conn.Bind(g.shm, 1, nil)
	if s.output, _, err = conn.Output(c.output); err != nil {
		conn.Close()
		return nil, err
	}
	if g.ext {
		sources, _ := conn.Bind(g.sources, 1, nil)
		copier, _ := conn.Bind(g.copier, 1, nil)
		s.source = conn.NewObject(nil)
		conn.Request(sources, wayland.SourceManagerCreateSource, s.source, s.output)
		options := uint32(0)
		if s.paintCursor {
			options = wayland.CopyPaintCursors
		}
		s.session, err = conn.NewCopySession(func(id uint32) error {
			return conn.Request(copier, wayland.CopyManagerCreateSession, id, s.source, options)
		}, s.changed)
	} else {
		s.screencopy, s.scVersion = conn.Bind(g.screencopy, 3, nil)
	}
	if err == nil {
		err = conn.Roundtrip()
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	go func() {
		var err error
		for err == nil {
			err = conn.Dispatch()
		}
		s.mu.Lock()
		s.fail(err)
		s.mu.Unlock()
	}()
	s.mu.Lock()
	s.kick()
	s.mu.Unlock()
	return s, nil
}

// next returns the newest frame, waiting for one until ctx is done or the
// stream fails, and no sooner than minFrameInterval after the last.
func (s *stream) next(ctx context.Context) (server.Frame, error) {
	s.mu.Lock()
	wait := minFrameInterval - time.Since(s.last)
	s.mu.Unlock()
	if wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		}
	}
	for {
		s.mu.Lock()
		f, err := s.newest, s.err
		if f != nil {
			s.newest = nil
			s.last = time.Now()
		}
		s.mu.Unlock()
		if f != nil {
			return f, nil
		}
		if err != nil {
			return nil, err
		}
		select {
		case <-s.wake:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *stream) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// fail ends the stream with err, unless it has ended. s.mu is held.
func (s *stream) fail(err error) {
	if s.err == nil {
		s.err = err
	}
	s.signal()
}

// changed takes a session's new constraints, dropping the buffers they no
// longer fit.
func (s *stream) changed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	con, stopped := s.session.Constraints()
	if stopped {
		s.fail(errStopped)
		return
	}
	s.free = slices.DeleteFunc(s.free, func(b *wayland.Buffer) bool {
		if b.Width != con.Width || b.Height != con.Height {
			b.Destroy()
			return true
		}
		return false
	})
	s.kick()
}

// kick starts a capture unless one is going, the stream ended or every
// buffer is taken. s.mu is held.
func (s *stream) kick() {
	if s.busy || s.err != nil || s.held >= slots {
		return
	}
	if s.session != nil {
		s.captureExt()
	} else {
		s.captureWlr()
	}
}

// buffer returns a free buffer of the shape given, or a new one. s.mu is
// held.
func (s *stream) buffer(width, height, stride int, format uint32) (*wayland.Buffer, error) {
	for i, b := range s.free {
		if b.Width == width && b.Height == height && b.Stride == stride && b.Format == format {
			s.free = slices.Delete(s.free, i, i+1)
			return b, nil
		}
	}
	for _, b := range s.free {
		b.Destroy()
	}
	s.free = nil
	return s.conn.NewBuffer(s.shm, width, height, stride, format)
}

// reuse puts b back among the free buffers, or destroys it once the stream
// closed. s.mu is held.
func (s *stream) reuse(b *wayland.Buffer) {
	if s.closed {
		b.Destroy()
		return
	}
	s.free = append(s.free, b)
}

// failed counts a failed capture and tries again after a while. s.mu is
// held.
func (s *stream) failed() {
	s.failures++
	if s.failures >= maxFailures {
		s.fail(fmt.Errorf("capture: the compositor failed %d captures in a row", s.failures))
		return
	}
	time.AfterFunc(retryDelay, func() {
		s.mu.Lock()
		s.kick()
		s.mu.Unlock()
	})
}

func (s *stream) captureExt() {
	con, _ := s.session.Constraints()
	if con.Gen == 0 || con.Gen <= s.waitGen {
		return
	}
	format, ok := wayland.Choose(con.Formats, formats)
	if !ok {
		s.fail(fmt.Errorf("capture: the compositor copies the screen into none of the formats taken, only %#x", con.Formats))
		return
	}
	b, err := s.buffer(con.Width, con.Height, con.Width*4, format)
	if err != nil {
		s.fail(err)
		return
	}
	s.busy, s.inflight = true, b
	s.session.Capture(b, func(at time.Time, reason int, ok bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.captured(b) {
			return
		}
		if ok {
			s.deliver(b, at, false)
			return
		}
		s.reuse(b)
		switch reason {
		case wayland.FailedStopped:
			s.fail(errStopped)
		case wayland.FailedBufferConstraints:
			// The compositor sends the new constraints, perhaps already.
			s.waitGen = con.Gen
			s.failures++
			if s.failures >= maxFailures {
				s.fail(fmt.Errorf("capture: the compositor failed %d captures in a row", s.failures))
				return
			}
			s.kick()
			time.AfterFunc(constraintsWait, func() {
				s.mu.Lock()
				s.waitGen = 0
				s.kick()
				s.mu.Unlock()
			})
		default:
			s.failed()
		}
	})
}

func (s *stream) captureWlr() {
	frame := s.conn.NewObject(nil)
	var (
		format                uint32
		width, height, stride int
		rank                  = len(formats)
		yInvert               bool
		b                     *wayland.Buffer
	)
	copyFrame := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed {
			return
		}
		var err error
		if rank == len(formats) {
			err = errors.New("capture: the compositor copies the screen into none of the formats taken")
		} else {
			b, err = s.buffer(width, height, stride, format)
		}
		if err != nil {
			s.conn.Request(frame, scFrameDestroy)
			s.busy = false
			s.fail(err)
			return
		}
		s.inflight = b
		op := uint16(scFrameCopyWithDamage)
		if s.first {
			op = scFrameCopy
		}
		s.conn.Request(frame, op, b.ID)
	}
	s.conn.Handle(frame, func(e *wayland.Event) {
		switch e.Opcode {
		case scFrameBuffer:
			f, w, h, st := e.Uint(), int(e.Uint()), int(e.Uint()), int(e.Uint())
			if i := slices.Index(formats, f); i >= 0 && i < rank {
				format, width, height, stride, rank = f, w, h, st, i
			}
			if s.scVersion < 3 {
				copyFrame()
			}
		case scFrameBufferDone:
			copyFrame()
		case scFrameFlags:
			yInvert = e.Uint()&scFlagYInvert != 0
		case scFrameReady:
			hi, lo, nsec := e.Uint(), e.Uint(), e.Uint()
			s.conn.Request(frame, scFrameDestroy)
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.captured(b) {
				s.first = false
				s.deliver(b, wayland.Monotonic(uint64(hi)<<32|uint64(lo), nsec), yInvert)
			}
		case scFrameFailed:
			s.conn.Request(frame, scFrameDestroy)
			s.mu.Lock()
			defer s.mu.Unlock()
			if b == nil {
				s.busy = false
				s.failed()
			} else if s.captured(b) {
				s.reuse(b)
				s.failed()
			}
		}
	})
	overlay := int32(0)
	if s.paintCursor {
		overlay = 1
	}
	s.busy = true
	s.conn.Request(s.screencopy, screencopyCaptureOutput, frame, overlay, s.output)
}

// captured ends the capture into b, reporting false when the stream
// closed and b is gone. s.mu is held.
func (s *stream) captured(b *wayland.Buffer) bool {
	s.busy = false
	if s.inflight == b {
		s.inflight = nil
	}
	if s.closed {
		b.Destroy()
		return false
	}
	return true
}

// deliver makes b's image the newest frame, in place of one Next has not
// taken, and starts the next capture. s.mu is held.
func (s *stream) deliver(b *wayland.Buffer, at time.Time, yInvert bool) {
	s.failures = 0
	if b.Format == wayland.FormatXBGR8888 || b.Format == wayland.FormatABGR8888 {
		SwapRB(b.Data, b.Width, b.Height, b.Stride)
	}
	if yInvert {
		flipRows(b.Data, b.Height, b.Stride)
	}
	if old := s.newest; old != nil {
		s.newest = nil
		if old.released.CompareAndSwap(false, true) {
			s.held--
			s.reuse(s.newestBuf)
		}
	}
	f := NewFrame(codec.Frame{
		Format: codec.BGRA,
		// The encoder takes even sizes.
		Width: b.Width &^ 1, Height: b.Height &^ 1,
		Data: b.Data, Stride: b.Stride,
	}, at, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.held--
		s.reuse(b)
		s.kick()
	})
	s.held++
	s.newest, s.newestBuf = f, b
	s.signal()
	s.kick()
}

// close ends the stream, destroying its buffers but those frames still
// hold, which go as the frames are done.
func (s *stream) close() {
	s.mu.Lock()
	s.closed = true
	s.fail(errors.New("capture: the stream closed"))
	for _, b := range s.free {
		b.Destroy()
	}
	s.free = nil
	if b := s.inflight; b != nil {
		s.inflight = nil
		b.Destroy()
	}
	if f := s.newest; f != nil {
		s.newest = nil
		if f.released.CompareAndSwap(false, true) {
			s.held--
			s.newestBuf.Destroy()
		}
	}
	s.mu.Unlock()
	if s.session != nil {
		s.session.Destroy()
		s.conn.Request(s.source, wayland.SourceDestroy)
	}
	s.conn.Close()
}
