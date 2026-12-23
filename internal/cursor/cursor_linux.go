//go:build linux && !android

package cursor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wayland"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// Requests and events of wl_seat and ext-image-copy-capture's cursor
// session, by opcode.
const (
	seatGetPointer = 0

	screencopyCaptureOutput = 0
	scFrameCopy             = 0
	scFrameDestroy          = 1
	scFrameBuffer           = 0
	scFrameFlags            = 1
	scFrameReady            = 2
	scFrameFailed           = 3
	scFrameBufferDone       = 6
	scFlagYInvert           = 1

	cursorDestroy           = 0
	cursorGetCaptureSession = 1
	cursorEnter             = 0
	cursorLeave             = 1
	cursorPosition          = 2
	cursorHotspot           = 3
)

const (
	// maxRestarts is how many times in a row Next opens a session again
	// after the compositor stopped one.
	maxRestarts = 3
	// retryDelay is how long a session waits to capture the cursor's image
	// again after the compositor failed to, and maxFailures how many
	// failures in a row end it.
	retryDelay  = 50 * time.Millisecond
	maxFailures = 40
)

// formats are the wl_shm formats the cursor's image is taken in, best
// first: with alpha, in BGRA's order and then RGBA's, before those without.
var formats = []uint32{wayland.FormatARGB8888, wayland.FormatABGR8888, wayland.FormatXRGB8888, wayland.FormatXBGR8888}

var errStopped = errors.New("cursor: the compositor stopped the cursor's capture")

// wlCursor follows the pointer's cursor over the primary output through
// ext-image-copy-capture's cursor session, on a Wayland connection of each
// session's own: the compositor reports its position and hot spot, and
// copies its image when it changes.
type wlCursor struct {
	connect func() (*wayland.Conn, error)
	// output is the name of the output followed, the primary one for "".
	output string
	s      *session
}

// New returns the cursor of this Wayland session's primary output. It fails
// on a compositor without ext-image-copy-capture, whose capture then paints
// the cursor into the picture.
func New() (server.Cursor, error) {
	c := &wlCursor{connect: wayland.Connect}
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := protocols(conn); err != nil {
		return nil, err
	}
	return c, nil
}

// NewDisplay returns the cursor over output name, the primary one for "",
// as New does.
func NewDisplay(name string) (server.Cursor, error) {
	c, err := New()
	if err != nil {
		return nil, err
	}
	c.(*wlCursor).output = name
	return c, nil
}

type globals struct {
	seat, shm, sources, copier, screencopy wayland.Global
	// paint is whether the compositor offers wlr-screencopy, which finds
	// the cursor's image the compositor copies clear.
	paint bool
}

func protocols(conn *wayland.Conn) (globals, error) {
	var g globals
	for _, need := range []struct {
		g    *wayland.Global
		name string
	}{
		{&g.seat, "wl_seat"},
		{&g.shm, "wl_shm"},
		{&g.sources, "ext_output_image_capture_source_manager_v1"},
		{&g.copier, "ext_image_copy_capture_manager_v1"},
	} {
		var ok bool
		if *need.g, ok = conn.Find(need.name); !ok {
			return g, fmt.Errorf("cursor: the compositor offers no %s", need.name)
		}
	}
	g.screencopy, g.paint = conn.Find("zwlr_screencopy_manager_v1")
	return g, nil
}

// Next returns the cursor's state once it changes, opening a session on a
// session's first call and closing it once ctx is done.
func (c *wlCursor) Next(ctx context.Context) (server.CursorState, error) {
	for restarts := 0; ; restarts++ {
		if err := ctx.Err(); err != nil {
			c.stop()
			return server.CursorState{}, err
		}
		if c.s == nil {
			s, err := c.open()
			if err != nil {
				return server.CursorState{}, err
			}
			c.s = s
		}
		st, err := c.s.next(ctx)
		if err == nil {
			return st, nil
		}
		c.stop()
		if ctx.Err() != nil || !errors.Is(err, errStopped) || restarts == maxRestarts {
			return server.CursorState{}, err
		}
	}
}

func (c *wlCursor) stop() {
	if c.s != nil {
		c.s.close()
		c.s = nil
	}
}

// session is one cursor session and the capture of its image.
//
// Hyprland copies only the images of cursors a client draws on a surface of
// its own, and leaves those it draws itself, as its default one and those
// of cursor-shape-v1, clear. For an image that comes clear the session
// takes the output through wlr-screencopy twice in one frame, with the
// cursor painted in and without, and keeps the pixels the cursor changes.
// A cursor that changes none is hidden, unless painting never found one: a
// compositor drawing software cursors has the cursor in every picture
// already, which the session then leaves to show.
type session struct {
	conn       *wayland.Conn
	shm        uint32
	output     uint32
	pointer    uint32
	source     uint32
	cursor     uint32
	screencopy uint32
	copy       *wayland.CopySession
	wake       chan struct{}

	mu sync.Mutex
	// inside is whether the cursor is over the output, at x, y, its hot
	// spot's pixel.
	inside     bool
	x, y       int
	hotX, hotY int
	// shape is the cursor's image, with no hot spot yet, and opaque whether
	// any of its pixels shows; dirty is whether it or its hot spot changed
	// since Next returned it.
	shape  *server.CursorShape
	opaque bool
	dirty  bool
	// clear is whether the compositor's copy of the image came clear, and
	// painting whether the screen is being taken to find it, again once
	// done when repaint.
	clear, painting, repaint bool
	// found is whether painting has found the cursor, which shows the
	// compositor draws it apart from the picture.
	found bool

	sent              bool
	lastX, lastY      int
	lastVisible       bool
	buf               *wayland.Buffer
	busy              bool
	waitGen, failures int
	err               error
	closed            bool
}

func (c *wlCursor) open() (*session, error) {
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	g, err := protocols(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	s := &session{conn: conn, wake: make(chan struct{}, 1)}
	s.shm, _ = conn.Bind(g.shm, 1, nil)
	if s.output, _, err = conn.Output(c.output); err != nil {
		conn.Close()
		return nil, err
	}
	if g.paint {
		s.screencopy, _ = conn.Bind(g.screencopy, 3, nil)
	}
	seat, _ := conn.Bind(g.seat, 1, nil)
	s.pointer = conn.NewObject(nil)
	conn.Request(seat, seatGetPointer, s.pointer)
	sources, _ := conn.Bind(g.sources, 1, nil)
	copier, _ := conn.Bind(g.copier, 1, nil)
	s.source = conn.NewObject(nil)
	conn.Request(sources, wayland.SourceManagerCreateSource, s.source, s.output)
	s.cursor = conn.NewObject(s.onCursor)
	conn.Request(copier, wayland.CopyManagerCreatePointerCursorSession, s.cursor, s.source, s.pointer)
	s.copy, err = conn.NewCopySession(func(id uint32) error {
		return conn.Request(s.cursor, cursorGetCaptureSession, id)
	}, s.changed)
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
	return s, nil
}

func (s *session) onCursor(e *wayland.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch e.Opcode {
	case cursorEnter:
		s.inside = true
		if s.clear {
			s.paint()
		}
	case cursorLeave:
		s.inside = false
	case cursorPosition:
		s.x, s.y = int(e.Int()), int(e.Int())
	case cursorHotspot:
		s.hotX, s.hotY = int(e.Int()), int(e.Int())
		s.dirty = true
	default:
		return
	}
	s.signal()
}

func (s *session) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// fail ends the session with err, unless it has ended. s.mu is held.
func (s *session) fail(err error) {
	if s.err == nil {
		s.err = err
	}
	s.signal()
}

func (s *session) changed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, stopped := s.copy.Constraints(); stopped {
		s.fail(errStopped)
		return
	}
	s.kick()
}

// kick captures the cursor's image unless a capture is going or the
// session ended. The compositor copies it once it changes. s.mu is held.
func (s *session) kick() {
	if s.busy || s.err != nil {
		return
	}
	con, _ := s.copy.Constraints()
	if con.Gen == 0 || con.Gen <= s.waitGen || con.Width <= 0 || con.Height <= 0 {
		return
	}
	format, ok := wayland.Choose(con.Formats, formats)
	if !ok {
		s.fail(fmt.Errorf("cursor: the compositor copies the cursor into none of the formats taken, only %#x", con.Formats))
		return
	}
	if b := s.buf; b == nil || b.Width != con.Width || b.Height != con.Height || b.Format != format {
		if b != nil {
			b.Destroy()
		}
		var err error
		if s.buf, err = s.conn.NewBuffer(s.shm, con.Width, con.Height, con.Width*4, format); err != nil {
			s.buf = nil
			s.fail(err)
			return
		}
	}
	b := s.buf
	s.busy = true
	s.copy.Capture(b, func(_ time.Time, reason int, ok bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.busy = false
		if s.closed {
			return
		}
		switch {
		case ok:
			s.failures = 0
			shape, opaque := shapeOf(b.Data, b.Width, b.Height, b.Stride, b.Format)
			s.clear = !opaque
			if s.clear && s.inside && s.screencopy != 0 {
				// The shape stays as it was until painting finds it.
				s.paint()
			} else {
				s.shape, s.opaque, s.dirty = shape, opaque, true
				s.signal()
			}
			s.kick()
		case reason == wayland.FailedStopped:
			s.fail(errStopped)
		default:
			if s.failures++; s.failures >= maxFailures {
				s.fail(fmt.Errorf("cursor: the compositor failed %d captures of the cursor in a row", s.failures))
				return
			}
			if reason == wayland.FailedBufferConstraints {
				// The compositor sends the new constraints, perhaps already.
				s.waitGen = con.Gen
				s.kick()
			}
			time.AfterFunc(retryDelay, func() {
				s.mu.Lock()
				s.waitGen = 0
				s.kick()
				s.mu.Unlock()
			})
		}
	})
}

// next returns the cursor's state once it differs from the last returned,
// with its shape when that changed.
func (s *session) next(ctx context.Context) (server.CursorState, error) {
	for {
		s.mu.Lock()
		st, ok := s.state()
		err := s.err
		s.mu.Unlock()
		if ok {
			return st, nil
		}
		if err != nil {
			return server.CursorState{}, err
		}
		select {
		case <-s.wake:
		case <-ctx.Done():
			return server.CursorState{}, ctx.Err()
		}
	}
}

// state returns the cursor's state and whether it changed. A cursor whose
// image shows nothing, as a game hiding it sets, is hidden. s.mu is held.
func (s *session) state() (server.CursorState, bool) {
	visible := s.inside && (s.shape == nil || s.opaque)
	var shape *server.CursorShape
	if s.dirty && s.shape != nil {
		sh := *s.shape
		sh.HotX = max(0, min(s.hotX, sh.Width-1))
		sh.HotY = max(0, min(s.hotY, sh.Height-1))
		shape = &sh
		s.dirty = false
	}
	if s.sent && shape == nil && s.x == s.lastX && s.y == s.lastY && visible == s.lastVisible {
		return server.CursorState{}, false
	}
	s.sent = true
	s.lastX, s.lastY, s.lastVisible = s.x, s.y, visible
	return server.CursorState{Shape: shape, X: s.x, Y: s.y, Visible: visible}, true
}

func (s *session) close() {
	s.mu.Lock()
	s.closed = true
	s.fail(errors.New("cursor: the session closed"))
	if s.buf != nil {
		s.buf.Destroy()
		s.buf = nil
	}
	s.mu.Unlock()
	s.copy.Destroy()
	s.conn.Request(s.cursor, cursorDestroy)
	s.conn.Request(s.source, wayland.SourceDestroy)
	s.conn.Close()
}

// shapeOf returns the cursor's image of a buffer in format, and whether any
// of its pixels shows.
func shapeOf(data []byte, width, height, stride int, format uint32) (*server.CursorShape, bool) {
	bgra := format == wayland.FormatARGB8888 || format == wayland.FormatXRGB8888
	alpha := format == wayland.FormatARGB8888 || format == wayland.FormatABGR8888
	pixels, opaque := StraightRGBA(data, width, height, stride, bgra, alpha)
	return &server.CursorShape{Width: width, Height: height, Pixels: pixels}, opaque
}

// paint finds the image of a cursor the compositor copied clear, from the
// output taken with the cursor painted in and without it in one frame.
// s.mu is held.
func (s *session) paint() {
	if s.screencopy == 0 || s.err != nil {
		return
	}
	if s.painting {
		s.repaint = true
		return
	}
	s.painting = true
	var shots [2]*shot
	left := len(shots)
	for i, overlay := range []int32{1, 0} {
		s.take(overlay, func(sh *shot) {
			shots[i] = sh
			if left--; left > 0 {
				return
			}
			s.painting = false
			with, without := shots[0], shots[1]
			if !s.closed && with != nil && without != nil && with.b.Format == without.b.Format &&
				with.b.Width == without.b.Width && with.b.Height == without.b.Height && with.yInvert == without.yInvert {
				con, _ := s.copy.Constraints()
				p := painted{
					with: with.b.Data, without: without.b.Data,
					width: with.b.Width, height: with.b.Height, stride: with.b.Stride,
					bgra:    with.b.Format == wayland.FormatXRGB8888 || with.b.Format == wayland.FormatARGB8888,
					yInvert: with.yInvert,
				}
				pixels, shows := p.cursorAt(s.x-s.hotX, s.y-s.hotY, con.Width, con.Height)
				s.shape = &server.CursorShape{Width: con.Width, Height: con.Height, Pixels: pixels}
				// Painting finds no cursor where the compositor draws it into
				// every picture, as Hyprland does with software cursors; until
				// it found one, a cursor it does not find is taken to be in
				// the picture rather than hidden.
				s.found = s.found || shows
				s.opaque, s.dirty = shows || !s.found, true
				s.signal()
			}
			for _, sh := range shots {
				if sh != nil {
					sh.b.Destroy()
				}
			}
			if s.repaint {
				s.repaint = false
				s.paint()
			}
		})
	}
}

// shot is the output as wlr-screencopy copied it.
type shot struct {
	b       *wayland.Buffer
	yInvert bool
}

// take copies the output, with the cursor painted in when overlay is 1, and
// calls done with s.mu held: with nil when the copy failed.
func (s *session) take(overlay int32, done func(*shot)) {
	frame := s.conn.NewObject(nil)
	var (
		format                uint32
		width, height, stride int
		rank                  = len(screenFormats)
		sh                    shot
	)
	finish := func(ok bool) {
		s.conn.Request(frame, scFrameDestroy)
		s.mu.Lock()
		defer s.mu.Unlock()
		if !ok {
			if sh.b != nil {
				sh.b.Destroy()
			}
			done(nil)
			return
		}
		done(&sh)
	}
	s.conn.Handle(frame, func(e *wayland.Event) {
		switch e.Opcode {
		case scFrameBuffer:
			f, w, h, st := e.Uint(), int(e.Uint()), int(e.Uint()), int(e.Uint())
			if i := slices.Index(screenFormats, f); i >= 0 && i < rank {
				format, width, height, stride, rank = f, w, h, st, i
			}
		case scFrameFlags:
			sh.yInvert = e.Uint()&scFlagYInvert != 0
		case scFrameBufferDone:
			var err error
			if rank < len(screenFormats) {
				sh.b, err = s.conn.NewBuffer(s.shm, width, height, stride, format)
			}
			if rank == len(screenFormats) || err != nil {
				finish(false)
				return
			}
			s.conn.Request(frame, scFrameCopy, sh.b.ID)
		case scFrameReady:
			finish(true)
		case scFrameFailed:
			finish(false)
		}
	})
	s.conn.Request(s.screencopy, screencopyCaptureOutput, frame, overlay, s.output)
}

// screenFormats are the wl_shm formats the screen is taken in to find the
// cursor, best first.
var screenFormats = []uint32{wayland.FormatXRGB8888, wayland.FormatARGB8888, wayland.FormatXBGR8888, wayland.FormatABGR8888}
