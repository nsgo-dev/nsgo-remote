package cursor

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// Open returns the cursor over display id, the primary one for "", in its
// pixels. lead says it is the first of the displays shown, which alone may
// use what only one cursor can, such as macOS's locked-screen bridge.
type Open func(id string, lead bool) (server.Cursor, error)

// Shown reports the cursor over what a selector shows: one display through
// a cursor of its own, or every display, each through its own, at the
// display's place in the picture of all.
type Shown struct {
	sel  *display.Selector
	open Open

	mu   sync.Mutex
	auth server.AuthRequester

	shown string
	one   server.Cursor
	all   *merged

	watchParent  context.Context
	watchChanged <-chan struct{}
	watchCtx     context.Context
	watchCancel  context.CancelFunc
}

var _ server.AuthAware = (*Shown)(nil)

// NewShown returns the cursor over what sel shows, through cursors open
// makes.
func NewShown(sel *display.Selector, open Open) *Shown {
	return &Shown{sel: sel, open: open}
}

// SetAuthRequester passes the session's credential requester to the
// cursors that take one.
func (c *Shown) SetAuthRequester(fn server.AuthRequester) {
	c.mu.Lock()
	c.auth = fn
	cursors := c.cursors()
	c.mu.Unlock()
	for _, cur := range cursors {
		if a, ok := cur.(server.AuthAware); ok {
			a.SetAuthRequester(fn)
		}
	}
}

// cursors returns the cursors open. The caller holds mu.
func (c *Shown) cursors() []server.Cursor {
	if c.one != nil {
		return []server.Cursor{c.one}
	}
	var list []server.Cursor
	if c.all != nil {
		for _, s := range c.all.slots {
			list = append(list, s.cursor)
		}
	}
	return list
}

func (c *Shown) opened(id string, lead bool) (server.Cursor, error) {
	cur, err := c.open(id, lead)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	fn := c.auth
	c.mu.Unlock()
	if a, ok := cur.(server.AuthAware); ok && fn != nil {
		a.SetAuthRequester(fn)
	}
	return cur, nil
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

// Next returns the cursor's state once it changes, or when ctx is done,
// when it stops every cursor. The first state after the selection changes
// carries the shape.
func (c *Shown) Next(ctx context.Context) (server.CursorState, error) {
	for {
		id, changed := c.sel.Shown()
		if id != c.shown || (c.one == nil && c.all == nil) {
			c.close()
			c.shown = id
			if err := c.start(); err != nil {
				return server.CursorState{}, err
			}
		}
		next := c.watchContext(ctx, changed)
		var st server.CursorState
		var err error
		if c.one != nil {
			st, err = c.one.Next(next)
		} else {
			st, err = c.all.next(next, c.sel)
		}
		if err == nil {
			return st, nil
		}
		c.close()
		if ctx.Err() != nil {
			return server.CursorState{}, ctx.Err()
		}
		select {
		case <-changed:
			continue
		default:
		}
		if errors.Is(err, errRelayout) {
			continue
		}
		return server.CursorState{}, err
	}
}

func (c *Shown) start() error {
	if c.shown != display.AllDisplays {
		cur, err := c.opened(c.shown, true)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.one = cur
		c.mu.Unlock()
		return nil
	}
	t, err := c.sel.Target()
	if err != nil {
		return err
	}
	all, err := newMerged(t, c.opened)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.all = all
	c.mu.Unlock()
	return nil
}

func (c *Shown) close() {
	c.stopWatch()
	c.mu.Lock()
	one, all := c.one, c.all
	c.one, c.all = nil, nil
	c.mu.Unlock()
	if one != nil {
		stopCursor(one)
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

// stopCursor stops c, which ends its session as Next sees a done context.
func stopCursor(c server.Cursor) { c.Next(done) }

// errRelayout reports that the displays changed while all are shown.
var errRelayout = errors.New("cursor: the displays changed")

// relayoutEvery is how often merged checks the displays for a change.
const relayoutEvery = time.Second

// merged follows the cursor over every display, each through a cursor of
// its own in a goroutine, and reports it on the display it is visible on,
// at that display's place in the picture of all.
type merged struct {
	target  display.Target
	slots   []*cursorSlot
	cancel  context.CancelFunc
	workers sync.WaitGroup
	wake    chan struct{}
	checked time.Time
	timer   *time.Timer

	// active is the slot the cursor was last visible on, sent the shape
	// last reported and last the state, once any is.
	active *cursorSlot
	sent   *server.CursorShape
	last   server.CursorState
	any    bool
}

type cursorSlot struct {
	cursor server.Cursor
	place  display.Placed

	mu      sync.Mutex
	state   server.CursorState
	shape   *server.CursorShape // the newest shape it reported
	fresh   bool
	visible bool
	err     error
}

func newMerged(t display.Target, open Open) (*merged, error) {
	ctx, cancel := context.WithCancel(context.Background())
	m := &merged{target: t, cancel: cancel, wake: make(chan struct{}, 1), checked: time.Now()}
	for i, p := range t.Shown {
		cur, err := open(p.ID, i == 0)
		if err != nil {
			m.close()
			return nil, err
		}
		s := &cursorSlot{cursor: cur, place: p}
		m.slots = append(m.slots, s)
		m.workers.Go(func() { m.follow(ctx, s) })
	}
	return m, nil
}

func (m *merged) follow(ctx context.Context, s *cursorSlot) {
	for {
		st, err := s.cursor.Next(ctx)
		s.mu.Lock()
		if err == nil {
			if st.Shape != nil {
				s.shape = st.Shape
			}
			s.state, s.visible, s.fresh = st, st.Visible, true
		} else if ctx.Err() == nil {
			s.err = err
		}
		s.mu.Unlock()
		select {
		case m.wake <- struct{}{}:
		default:
		}
		if err != nil {
			return
		}
	}
}

// next returns the merged state once it changes.
func (m *merged) next(ctx context.Context, sel *display.Selector) (server.CursorState, error) {
	for {
		if time.Since(m.checked) >= relayoutEvery {
			m.checked = time.Now()
			if t, err := sel.Target(); err == nil && !t.Same(m.target) {
				return server.CursorState{}, errRelayout
			}
		}
		if st, ok, err := m.merge(); err != nil || ok {
			return st, err
		}
		if m.timer == nil {
			m.timer = time.NewTimer(relayoutEvery)
		} else {
			m.timer.Reset(relayoutEvery)
		}
		select {
		case <-m.wake:
		case <-m.timer.C:
		case <-ctx.Done():
			m.timer.Stop()
			return server.CursorState{}, ctx.Err()
		}
		m.timer.Stop()
	}
}

// merge takes what the cursors reported: the cursor shows on the display
// it is visible on, which keeps it while it stays visible there, and hides
// once it is visible on none.
func (m *merged) merge() (server.CursorState, bool, error) {
	changed := false
	for _, s := range m.slots {
		s.mu.Lock()
		fresh, err := s.fresh, s.err
		s.fresh = false
		s.mu.Unlock()
		if err != nil {
			return server.CursorState{}, false, err
		}
		changed = changed || fresh
	}
	if !changed {
		return server.CursorState{}, false, nil
	}
	if m.active == nil {
		m.active = m.slots[0]
	}
	if !m.active.isVisible() {
		for _, s := range m.slots {
			if s.isVisible() {
				m.active = s
				break
			}
		}
	}
	a := m.active
	a.mu.Lock()
	st, shape := a.state, a.shape
	a.mu.Unlock()
	out := server.CursorState{Visible: st.Visible}
	out.X, out.Y = placeOf(a.place, st.X, st.Y)
	if shape != nil && shape != m.sent {
		out.Shape, m.sent = shape, shape
	}
	if m.any && out.Shape == nil && out.X == m.last.X && out.Y == m.last.Y && out.Visible == m.last.Visible {
		return server.CursorState{}, false, nil
	}
	m.any, m.last = true, out
	return out, true, nil
}

func (s *cursorSlot) isVisible() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.visible
}

// placeOf returns a display's pixel x, y at its place in the picture.
func placeOf(p display.Placed, x, y int) (int, int) {
	r := p.Place
	if p.Width > 0 && p.Height > 0 {
		x = r.Min.X + x*r.Dx()/p.Width
		y = r.Min.Y + y*r.Dy()/p.Height
	}
	return x, y
}

func (m *merged) close() {
	m.cancel()
	m.workers.Wait()
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	for _, s := range m.slots {
		stopCursor(s.cursor)
	}
}
