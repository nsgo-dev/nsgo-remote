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
	"github.com/nsgo-dev/nsgo-remote/internal/x11"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// maxAreaRetries is how many times in a row a frame is taken again after
// the server failed it, as while the screen's size changes.
const maxAreaRetries = 5

// xCapturer captures the X11 screen's primary area on a connection of each
// session's own: DAMAGE reports when the screen changes, and MIT-SHM copies
// it into shared memory, or GetImage where the server cannot reach it.
type xCapturer struct {
	connect func() (*x11.Conn, error)
	s       *xStream
}

// NewX11 returns the capturer of this X11 display's primary area, the
// primary output's or else the one at the screen's top left. It fails on
// Xwayland, whose screen shows only X clients' windows.
func NewX11() (server.Capturer, error) {
	c := &xCapturer{connect: x11.Connect}
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if conn.IsXwayland() {
		return nil, errors.New("capture: the display is Xwayland, which shows only X clients' windows")
	}
	if _, err := pixelOrder(conn); err != nil {
		return nil, err
	}
	if _, err := conn.Init(x11.Damage); err != nil {
		return nil, err
	}
	return c, nil
}

// pixelOrder reports whether the screen's pixels lie in memory as RGBA,
// whose red and blue the encoder swaps, rather than BGRA; it fails for any
// but 32 bits a pixel of 8-bit colors.
func pixelOrder(conn *x11.Conn) (rgba bool, err error) {
	sc := conn.Screen
	v := sc.RootVisual
	bpp := conn.BitsPerPixel(sc.RootDepth)
	if bpp == 32 && conn.Setup().ImageByteOrder == 0 && v.GreenMask == 0xFF00 {
		switch {
		case v.RedMask == 0xFF0000 && v.BlueMask == 0xFF:
			return false, nil
		case v.RedMask == 0xFF && v.BlueMask == 0xFF0000:
			return true, nil
		}
	}
	return false, fmt.Errorf("capture: the screen's pixels are depth %d at %d bits, red %#x, green %#x and blue %#x, not 8-bit colors in 32 bits",
		sc.RootDepth, bpp, v.RedMask, v.GreenMask, v.BlueMask)
}

// Next returns the newest picture once the screen changed since the last,
// at most about 60 a second. It opens a stream on a session's first call
// and closes it once ctx is done.
func (c *xCapturer) Next(ctx context.Context) (server.Frame, error) {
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
	if err != nil {
		c.stop()
		return nil, err
	}
	return f, nil
}

func (c *xCapturer) stop() {
	if c.s != nil {
		c.s.close()
		c.s = nil
	}
}

// xStream is a session's connection, its damage and its segments.
type xStream struct {
	conn        *x11.Conn
	damage      uint32
	rgba        bool
	damageEvent byte
	// shm is whether the server attaches segments; once it fails to, the
	// stream takes images by GetImage.
	shm  bool
	wake chan struct{}

	mu sync.Mutex
	// dirty is whether the screen changed since the last picture, and
	// stale whether the primary area may have.
	dirty, stale bool
	area         x11.Area
	last         time.Time
	// free are segments to copy into, of size bytes, and made how many
	// there are, free or held by frames.
	free   []*x11.Segment
	size   int
	made   int
	closed bool
}

func (c *xCapturer) open() (*xStream, error) {
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	s := &xStream{conn: conn, shm: true, dirty: true, stale: true, wake: make(chan struct{}, 1)}
	if s.rgba, err = pixelOrder(conn); err != nil {
		conn.Close()
		return nil, err
	}
	ext, err := conn.Init(x11.Damage)
	if err != nil {
		conn.Close()
		return nil, err
	}
	s.damageEvent = ext.FirstEvent + x11.DamageNotify
	conn.OnEvent(s.onEvent)
	if err = conn.WatchArea(); err == nil {
		s.damage, err = conn.NewDamage(conn.Screen.Root, x11.DamageReportNonEmpty)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	if _, err := conn.Init(x11.MITSHM); err != nil {
		s.shm = false
	}
	return s, nil
}

func (s *xStream) onEvent(e x11.Event) {
	s.mu.Lock()
	switch {
	case e.Type == s.damageEvent:
		s.dirty = true
	case s.conn.AreaChanged(e):
		s.dirty, s.stale = true, true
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

// next waits for the screen to change, no sooner than minFrameInterval
// after the last picture, and takes it.
func (s *xStream) next(ctx context.Context) (server.Frame, error) {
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
		case <-s.conn.Done():
			t.Stop()
			return nil, s.conn.Err()
		}
	}
	for retries := 0; ; {
		s.mu.Lock()
		dirty, stale := s.dirty, s.stale
		s.dirty, s.stale = false, false
		s.mu.Unlock()
		if !dirty {
			select {
			case <-s.wake:
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-s.conn.Done():
				return nil, s.conn.Err()
			}
			continue
		}
		if stale {
			area, err := s.conn.PrimaryArea()
			if err != nil {
				return nil, err
			}
			s.mu.Lock()
			s.area = area
			s.mu.Unlock()
		}
		f, err := s.take(ctx)
		if err == nil {
			return f, nil
		}
		var xerr *x11.Error
		if !errors.As(err, &xerr) || retries == maxAreaRetries {
			return nil, err
		}
		// The screen may have shrunk under the area since it was found.
		retries++
		s.mu.Lock()
		s.dirty, s.stale = true, true
		s.mu.Unlock()
	}
}

// take copies the area as it is now into a frame.
func (s *xStream) take(ctx context.Context) (server.Frame, error) {
	s.mu.Lock()
	a := s.area
	s.mu.Unlock()
	if a.Width <= 1 || a.Height <= 1 {
		return nil, fmt.Errorf("capture: the screen's area is %dx%d", a.Width, a.Height)
	}
	stride := a.Width * 4
	var seg *x11.Segment
	if s.shm {
		var err error
		if seg, err = s.segment(ctx, stride*a.Height); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			s.shm = false
		}
	}
	// What changes from here on reports again, so no change goes unseen.
	if err := s.conn.Repair(s.damage); err != nil {
		s.release(seg)
		return nil, err
	}
	at := time.Now()
	var data []byte
	release := func() {}
	if seg != nil {
		if err := seg.GetImage(s.conn.Screen.Root, a); err != nil {
			s.release(seg)
			return nil, err
		}
		data = seg.Data
		release = func() { s.release(seg) }
	} else {
		var err error
		if data, err = s.conn.GetImage(s.conn.Screen.Root, a); err != nil {
			return nil, err
		}
		if len(data) < stride*a.Height {
			return nil, errors.New("capture: the server's image is short")
		}
	}
	if s.rgba {
		SwapRB(data, a.Width, a.Height, stride)
	}
	s.mu.Lock()
	s.last = time.Now()
	s.mu.Unlock()
	return NewFrame(codec.Frame{
		Format: codec.BGRA,
		// The encoder takes even sizes.
		Width: a.Width &^ 1, Height: a.Height &^ 1,
		Data: data[:stride*a.Height], Stride: stride,
	}, at, release), nil
}

// segment returns a free segment of size bytes, making one while fewer
// than slots are, or else waiting for a frame to be done with one.
func (s *xStream) segment(ctx context.Context, size int) (*x11.Segment, error) {
	for {
		s.mu.Lock()
		if s.size != size {
			for _, seg := range s.free {
				seg.Destroy()
				s.made--
			}
			s.free, s.size = nil, size
		}
		if n := len(s.free); n > 0 {
			seg := s.free[n-1]
			s.free = s.free[:n-1]
			s.mu.Unlock()
			return seg, nil
		}
		if s.made < slots {
			s.made++
			s.mu.Unlock()
			seg, err := s.conn.NewSegment(size)
			if err != nil {
				s.mu.Lock()
				s.made--
				s.mu.Unlock()
			}
			return seg, err
		}
		s.mu.Unlock()
		// A frame done puts its segment back and wakes the stream; damage
		// meanwhile stays dirty for the next picture.
		select {
		case <-s.wake:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.conn.Done():
			return nil, s.conn.Err()
		}
	}
}

// release puts seg back among the free segments, or destroys it once the
// stream closed or its size changed.
func (s *xStream) release(seg *x11.Segment) {
	if seg == nil {
		return
	}
	s.mu.Lock()
	if s.closed || len(seg.Data) != s.size {
		s.made--
		s.mu.Unlock()
		seg.Destroy()
	} else {
		s.free = append(s.free, seg)
		s.mu.Unlock()
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// close ends the stream, destroying its free segments; those frames still
// hold go as the frames are done, once the connection closed.
func (s *xStream) close() {
	s.mu.Lock()
	s.closed = true
	free := slices.Clone(s.free)
	s.free = nil
	s.made -= len(free)
	s.mu.Unlock()
	for _, seg := range free {
		seg.Destroy()
	}
	s.conn.Close()
}
