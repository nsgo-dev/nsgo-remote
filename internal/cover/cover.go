// Package cover hides a computer's displays from whoever is at it while the
// captures of them go on: the privacy screen of server.PrivacyScreen.
package cover

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// Text is what the cover says, in the middle of every display: Line why the
// screen is dark, Hint that holding Esc brings it back.
type Text struct{ Line, Hint string }

// English is the default Text.
var English = Text{
	Line: "This screen is hidden while the computer is used from another device",
	Hint: "Hold Esc to show it",
}

const (
	// tick is how often the lift key and the lock are looked at, and fitEvery
	// how often the displays are.
	tick     = 100 * time.Millisecond
	fitEvery = 500 * time.Millisecond
	// liftAfter is how long the lift key must be held.
	liftAfter = 1500 * time.Millisecond
	// settle gives a panel just shown time to reach the screen.
	settle = 120 * time.Millisecond
	// fitGrace is how long displays that change, or come back after a lock,
	// may stay without a cover that is proven to work.
	fitGrace = 6 * time.Second
)

// stuckAfter is how long panels may take to go before the process that owns
// them is taken for stuck.
var stuckAfter = 3 * time.Second

// screen is a display and its place.
type screen struct {
	id                  uint32
	x, y, width, height float64
}

// panel is a window that covers one display and lets input through. It starts
// out clear but for a small mark.
type panel interface {
	// seen reports whether captures still show the mark.
	seen(ctx context.Context) (bool, error)
	// darken turns it from its mark into the cover.
	darken(t Text)
	// raise keeps it above the other windows.
	raise()
	// close takes it away, whatever else runs, and does nothing once it is.
	close()
}

// desk is what a cover needs of the system.
type desk interface {
	// ready reports why this process can show no window at all.
	ready() error
	// locked reports whether the lock screen is up.
	locked() bool
	screens() []screen
	open(s screen) (panel, error)
	// exclude has every capture leave out panels, and nothing else.
	exclude(ctx context.Context, panels []panel) error
	// watch starts looking at the lift key, until stop, or says why it cannot:
	// a cover nobody can lift must not go up.
	watch() (stop func(), err error)
	// held reports whether the lift key is down at the computer.
	held() bool
}

var (
	// errSeen reports a system whose captures show the cover too, which no
	// retry changes.
	errSeen = errors.New("cover: captures of this computer show the cover too")
	// errStuck reports a cover still over the displays though it was to go.
	errStuck = errors.New("cover: the program that shows the cover does not respond, so the cover stays until it ends")

	// Why a cover goes, besides the errors that keep it from staying.
	errLifted = errors.New("cover: lifted at the computer")
	errHidden = errors.New("cover: hidden")
	errNotUp  = errors.New("cover: did not go up")
)

// Cover covers every display of a desk, once for all who ask for it.
type Cover struct {
	desk desk

	mu    sync.Mutex
	text  Text
	stuck func()
	// last is the cover that is up, or the one before, which may still be
	// going.
	last *shown
}

// SetText changes what the next cover says; empty fields use English.
func (c *Cover) SetText(t Text) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.text = Text{Line: cmp.Or(t.Line, English.Line), Hint: cmp.Or(t.Hint, English.Hint)}
}

// OnStuck has f called when a cover is still over the displays seconds after
// it was to go, as where the main thread no longer answers: ending the process
// is then the one way to show them.
func (c *Cover) OnStuck(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stuck = f
}

// request is one Show that has not been hidden.
type request struct{ ended func(error) }

// Show covers the displays, once their captures are proven to leave the cover
// out. While the lock screen is up it waits for that to go. See
// server.PrivacyScreen for the rest.
func (c *Cover) Show(ctx context.Context, ended func(error)) (hide func(), err error) {
	r := &request{ended: ended}
	s, err := c.join(ctx, r)
	if err != nil {
		return nil, err
	}
	hide = func() { c.hide(s, r) }
	select {
	case <-s.first:
	case <-s.gone: // lifted before it was up
	case <-ctx.Done():
		hide()
		return nil, ctx.Err()
	}
	if err := context.Cause(s.ctx); errors.Is(err, errNotUp) {
		<-s.gone
		return nil, s.notUp
	}
	return hide, nil
}

// join adds r to the cover that is up, or to a new one once the one before is
// gone.
func (c *Cover) join(ctx context.Context, r *request) (*shown, error) {
	for {
		c.mu.Lock()
		s := c.last
		if s != nil && s.ctx.Err() == nil {
			s.requests = append(s.requests, r)
			c.mu.Unlock()
			return s, nil
		}
		if s == nil || isClosed(s.done) {
			s, err := c.startLocked(r)
			c.mu.Unlock()
			return s, err
		}
		c.mu.Unlock()
		select {
		case <-s.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * stuckAfter):
			return nil, errStuck
		}
	}
}

func (c *Cover) startLocked(r *request) (*shown, error) {
	if err := c.desk.ready(); err != nil {
		return nil, err
	}
	stop, err := c.desk.watch()
	if err != nil {
		return nil, err
	}
	s := &shown{
		desk: c.desk, text: c.text, requests: []*request{r},
		first: make(chan struct{}), gone: make(chan struct{}), done: make(chan struct{}),
		lock: make(chan struct{}, 1),
	}
	s.ctx, s.end = context.WithCancelCause(context.Background())
	c.last = s
	kept := make(chan struct{})
	go func() { defer close(kept); s.end(s.keep()) }()
	go s.watchLift()
	go func() {
		<-s.ctx.Done()
		c.takeAway(s)
		<-kept
		_ = s.desk.exclude(context.Background(), nil)
		stop()
		close(s.done)
	}()
	return s, nil
}

// hide ends r. The cover goes with the last of its requests, and hide returns
// once it is gone, or stuck.
func (c *Cover) hide(s *shown, r *request) {
	c.mu.Lock()
	s.requests = slices.DeleteFunc(s.requests, func(o *request) bool { return o == r })
	if len(s.requests) == 0 {
		s.end(errHidden)
	}
	going := s.ctx.Err() != nil
	c.mu.Unlock()
	if going {
		<-s.gone
	}
}

// takeAway closes the panels of s, which ended, whatever its other goroutines
// wait for, and tells who asked for it.
func (c *Cover) takeAway(s *shown) {
	closed := make(chan struct{})
	go func() { defer close(closed); s.closeAll() }()
	why := context.Cause(s.ctx)
	if errors.Is(why, errLifted) {
		why = nil
	}
	select {
	case <-closed:
	case <-time.After(stuckAfter):
		why = errStuck
	}
	close(s.gone)
	c.mu.Lock()
	requests, stuck := s.requests, c.stuck
	s.requests = nil
	c.mu.Unlock()
	if !errors.Is(why, errNotUp) && !errors.Is(why, errHidden) {
		for _, r := range requests {
			r.ended(why)
		}
	}
	if errors.Is(why, errStuck) && stuck != nil {
		stuck()
	}
	<-closed
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// shown is one cover, from the Show that has it go up until it is gone.
type shown struct {
	desk desk
	text Text
	// ctx is done, with why, once the cover is to go, which end says.
	ctx context.Context
	end context.CancelCauseFunc

	first chan struct{} // closed once it is up, waits for the lock screen to go, or failed with notUp
	gone  chan struct{} // closed once no panel is left, or they are stuck
	done  chan struct{} // closed once nothing of it is left
	notUp error

	requests []*request // guarded by Cover.mu

	// lock guards open, every panel there is, and is held while one is made or
	// closed, so that none comes after closeAll. It is a channel, since time in
	// a synctest bubble stands still while a goroutine waits for a mutex.
	lock chan struct{}
	open []panel
	over bool

	// What keep alone uses: its panels and what each covers.
	screens []screen
	panels  []panel
}

// watchLift ends the cover once the lift key was held long enough. It waits
// for nothing else, so that the key works whatever keep is busy with.
func (s *shown) watchLift() {
	t := time.NewTicker(tick)
	defer t.Stop()
	var down time.Time
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
		if now := time.Now(); !s.desk.held() {
			down = time.Time{}
		} else if down.IsZero() {
			down = now
		} else if now.Sub(down) >= liftAfter {
			s.end(errLifted)
			return
		}
	}
}

// keep puts the cover up and keeps it there until ctx is done or it cannot
// stay, and returns why.
func (s *shown) keep() error {
	if !s.desk.locked() {
		if err := s.fit(s.ctx); err != nil && s.ctx.Err() == nil {
			s.notUp = err
			s.end(errNotUp)
		}
	}
	close(s.first)
	t := time.NewTicker(tick)
	defer t.Stop()
	fitted := time.Now()
	var failing time.Time
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case <-t.C:
		}
		if s.desk.locked() {
			// The client unlocks the computer from a picture of the lock
			// screen.
			s.clear()
			fitted, failing = time.Time{}, time.Time{}
			continue
		}
		now := time.Now()
		if now.Sub(fitted) < fitEvery {
			continue
		}
		err := s.fit(s.ctx)
		fitted = time.Now()
		switch {
		case err == nil:
			failing = time.Time{}
		case errors.Is(err, errSeen):
			return err
		case failing.IsZero():
			failing = now
		case now.Sub(failing) >= fitGrace && !s.desk.locked():
			return err
		}
	}
}

// add opens a panel over sc, unless the cover is to go.
func (s *shown) add(sc screen) (panel, error) {
	s.lock <- struct{}{}
	defer func() { <-s.lock }()
	if s.over {
		return nil, context.Canceled
	}
	p, err := s.desk.open(sc)
	if err == nil {
		s.open = append(s.open, p)
	}
	return p, err
}

func (s *shown) close(panels []panel) {
	s.lock <- struct{}{}
	defer func() { <-s.lock }()
	for _, p := range panels {
		p.close()
	}
	s.open = slices.DeleteFunc(s.open, func(p panel) bool { return slices.Contains(panels, p) })
}

// closeAll closes every panel, and keeps more from opening.
func (s *shown) closeAll() {
	s.lock <- struct{}{}
	defer func() { <-s.lock }()
	s.over = true
	for _, p := range s.open {
		p.close()
	}
	s.open = nil
}

// fit covers the displays that have no cover yet, and takes the covers of
// those gone or changed. A new cover shows only its mark until the captures
// are proven to leave it out; on an error the ones before stay as they are.
func (s *shown) fit(ctx context.Context) error {
	now := s.desk.screens()
	var screens []screen
	var panels, stale []panel
	for i, sc := range s.screens {
		if slices.Contains(now, sc) {
			screens, panels = append(screens, sc), append(panels, s.panels[i])
		} else {
			stale = append(stale, s.panels[i])
		}
	}
	var fresh []panel
	for _, sc := range now {
		if slices.Contains(screens, sc) {
			continue
		}
		p, err := s.add(sc)
		if err != nil {
			s.drop(ctx, fresh)
			return err
		}
		screens, fresh = append(screens, sc), append(fresh, p)
	}
	if len(fresh) > 0 {
		if err := s.prove(ctx, fresh); err != nil {
			s.drop(ctx, fresh)
			return err
		}
	}
	for _, p := range fresh {
		p.darken(s.text)
	}
	s.close(stale)
	s.screens, s.panels = screens, append(panels, fresh...)
	if len(stale) > 0 {
		_ = s.desk.exclude(ctx, s.panels) // it left these out already
	}
	for _, p := range s.panels {
		p.raise()
	}
	return nil
}

// prove has the captures leave fresh out beside the panels already up, and
// looks whether they do.
func (s *shown) prove(ctx context.Context, fresh []panel) error {
	if err := s.desk.exclude(ctx, slices.Concat(s.panels, fresh)); err != nil {
		return err
	}
	select {
	case <-time.After(settle):
	case <-ctx.Done():
		return ctx.Err()
	}
	errs := make([]error, len(fresh))
	var wait sync.WaitGroup
	for i, p := range fresh {
		wait.Go(func() {
			seen, err := p.seen(ctx)
			if seen {
				err = errSeen
			}
			errs[i] = err
		})
	}
	wait.Wait()
	return errors.Join(errs...)
}

func (s *shown) drop(ctx context.Context, fresh []panel) {
	if len(fresh) > 0 {
		s.close(fresh)
		_ = s.desk.exclude(ctx, s.panels)
	}
}

// clear takes the panels away for as long as the lock screen is up.
func (s *shown) clear() {
	if len(s.panels) == 0 {
		return
	}
	s.close(s.panels)
	s.screens, s.panels = nil, nil
	_ = s.desk.exclude(s.ctx, nil)
}
