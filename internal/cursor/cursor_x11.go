//go:build linux && !android

package cursor

import (
	"context"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/x11"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// pointerPoll is how often an X11 cursor reads where the pointer is, which
// the server reports by no event.
var pointerPoll = 8 * time.Millisecond

// xCursor follows the X11 cursor over the primary area on a connection of
// each session's own: XFIXES reports when its image changes, and the
// pointer's position is read as it moves.
type xCursor struct {
	connect func() (*x11.Conn, error)
	s       *xSession
}

// NewX11 returns the cursor of this X11 display's primary area.
func NewX11() (server.Cursor, error) {
	c := &xCursor{connect: x11.Connect}
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.Init(x11.XFixes); err != nil {
		return nil, err
	}
	return c, nil
}

// Next returns the cursor's state once it changes, opening a connection on
// a session's first call and closing it once ctx is done.
func (c *xCursor) Next(ctx context.Context) (server.CursorState, error) {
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
	if err != nil {
		c.stop()
	}
	return st, err
}

func (c *xCursor) stop() {
	if c.s != nil {
		c.s.conn.Close()
		c.s = nil
	}
}

type xSession struct {
	conn        *x11.Conn
	cursorEvent byte
	wake        chan struct{}

	mu sync.Mutex
	// shapeChanged is whether the image changed since it was read, and
	// stale whether the primary area may have.
	shapeChanged, stale bool

	area x11.Area
	// serial is the image's last read, if read; opaque is whether any of
	// its pixels shows, as a game hiding the cursor sets none.
	serial       uint32
	read, opaque bool

	sent         bool
	lastX, lastY int
	lastVisible  bool
}

func (c *xCursor) open() (*xSession, error) {
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	ext, err := conn.Init(x11.XFixes)
	if err != nil {
		conn.Close()
		return nil, err
	}
	s := &xSession{conn: conn, cursorEvent: ext.FirstEvent + x11.XFixesCursorNotify,
		shapeChanged: true, stale: true, wake: make(chan struct{}, 1)}
	conn.OnEvent(s.onEvent)
	if err = conn.WatchArea(); err == nil {
		err = conn.SelectCursorInput(conn.Screen.Root, x11.CursorNotifyMask)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return s, nil
}

func (s *xSession) onEvent(e x11.Event) {
	s.mu.Lock()
	switch {
	case e.Type == s.cursorEvent:
		s.shapeChanged = true
	case s.conn.AreaChanged(e):
		s.stale = true
	default:
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// next returns the cursor's state once it differs from the last returned,
// with its image when that changed.
func (s *xSession) next(ctx context.Context) (server.CursorState, error) {
	t := time.NewTicker(pointerPoll)
	defer t.Stop()
	for {
		st, ok, err := s.state()
		if err != nil {
			return server.CursorState{}, err
		}
		if ok {
			return st, nil
		}
		select {
		case <-s.wake:
		case <-t.C:
		case <-ctx.Done():
			return server.CursorState{}, ctx.Err()
		case <-s.conn.Done():
			return server.CursorState{}, s.conn.Err()
		}
	}
}

// state reads the cursor's state, and reports whether it changed.
func (s *xSession) state() (server.CursorState, bool, error) {
	s.mu.Lock()
	changed, stale := s.shapeChanged, s.stale
	s.shapeChanged, s.stale = false, false
	s.mu.Unlock()
	if stale {
		a, err := s.conn.PrimaryArea()
		if err != nil {
			return server.CursorState{}, false, err
		}
		s.area = a
	}
	var x, y int
	var shape *server.CursorShape
	onScreen := true
	if changed {
		im, err := s.conn.Cursor()
		if err != nil {
			return server.CursorState{}, false, err
		}
		x, y = im.X, im.Y
		if im.Serial != s.serial || !s.read {
			s.serial, s.read = im.Serial, true
			s.opaque = false
			if im.Width > 0 && im.Height > 0 {
				var pixels []byte
				pixels, s.opaque = StraightRGBA(im.Pixels, im.Width, im.Height, im.Width*4, true, true)
				shape = &server.CursorShape{
					Width: im.Width, Height: im.Height, Pixels: pixels,
					HotX: max(0, min(im.HotX, im.Width-1)), HotY: max(0, min(im.HotY, im.Height-1)),
				}
			}
		}
	} else {
		var err error
		if x, y, onScreen, err = s.conn.Pointer(); err != nil {
			return server.CursorState{}, false, err
		}
	}
	a := s.area
	x, y = x-a.X, y-a.Y
	inside := onScreen && x >= 0 && y >= 0 && x < a.Width && y < a.Height
	visible := inside && s.opaque
	if s.sent && shape == nil && x == s.lastX && y == s.lastY && visible == s.lastVisible {
		return server.CursorState{}, false, nil
	}
	s.sent = true
	s.lastX, s.lastY, s.lastVisible = x, y, visible
	return server.CursorState{Shape: shape, X: x, Y: y, Visible: visible}, true, nil
}
