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
	// hideWait bounds how long Hide waits for a main thread that is busy: the
	// panels still go, right after.
	hideWait = 3 * time.Second
)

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

// errSeen reports a system whose captures show the cover too, which no retry
// changes.
var errSeen = errors.New("cover: captures of this computer show the cover too")

// Cover covers every display of a desk.
type Cover struct {
	desk desk
	text Text

	mu sync.Mutex
	up *shown
}

// SetText changes what the next Show says; empty fields use English.
func (c *Cover) SetText(t Text) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.text = Text{Line: cmp.Or(t.Line, English.Line), Hint: cmp.Or(t.Hint, English.Hint)}
}

// Show covers the displays, once their captures are proven to leave the cover
// out. While the lock screen is up it waits for that to go. See
// server.PrivacyScreen for the rest.
func (c *Cover) Show(ctx context.Context, ended func(error)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.desk.ready(); err != nil {
		return err
	}
	c.hideLocked()
	stop, err := c.desk.watch()
	if err != nil {
		return err
	}
	s := &shown{desk: c.desk, text: c.text, ended: ended, stop: stop, done: make(chan struct{})}
	if !c.desk.locked() {
		if err := s.fit(ctx); err != nil {
			s.clear()
			stop()
			return err
		}
	}
	run, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	c.up = s
	go s.run(run)
	return nil
}

// Hide takes the cover away.
func (c *Cover) Hide() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hideLocked()
}

func (c *Cover) hideLocked() {
	if c.up == nil {
		return
	}
	c.up.cancel()
	select {
	case <-c.up.done:
	case <-time.After(hideWait):
	}
	c.up = nil
}

// shown is one cover while it is up. Only its goroutine touches it once it
// runs.
type shown struct {
	desk   desk
	text   Text
	ended  func(error)
	stop   func() // stops looking at the lift key
	cancel context.CancelFunc
	done   chan struct{}

	screens []screen // what each of panels covers
	panels  []panel
}

func (s *shown) run(ctx context.Context) {
	err, byItself := s.keep(ctx)
	s.clear()
	s.stop()
	s.cancel()
	close(s.done)
	if byItself {
		s.ended(err)
	}
}

// keep keeps the cover up until ctx is done or it cannot stay, which it
// reports with why, or with nil once somebody lifted it.
func (s *shown) keep(ctx context.Context) (err error, byItself bool) {
	t := time.NewTicker(tick)
	defer t.Stop()
	fitted := time.Now()
	var down, failing time.Time
	for {
		select {
		case <-ctx.Done():
			return nil, false
		case <-t.C:
		}
		now := time.Now()
		if !s.desk.held() {
			down = time.Time{}
		} else if down.IsZero() {
			down = now
		} else if now.Sub(down) >= liftAfter {
			return nil, true
		}
		if s.desk.locked() {
			// The client unlocks the computer from a picture of the lock
			// screen.
			s.clear()
			fitted, failing = time.Time{}, time.Time{}
			continue
		}
		if now.Sub(fitted) < fitEvery {
			continue
		}
		err := s.fit(ctx)
		fitted = time.Now()
		switch {
		case err == nil:
			failing = time.Time{}
		case ctx.Err() != nil:
			return nil, false
		case errors.Is(err, errSeen):
			return err, true
		case failing.IsZero():
			failing = now
		case now.Sub(failing) >= fitGrace && !s.desk.locked():
			return err, true
		}
	}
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
		p, err := s.desk.open(sc)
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
	for _, p := range stale {
		p.close()
	}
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
	for _, p := range fresh {
		p.close()
	}
	if len(fresh) > 0 {
		_ = s.desk.exclude(ctx, s.panels)
	}
}

// clear takes every panel away.
func (s *shown) clear() {
	if len(s.panels) == 0 {
		return
	}
	for _, p := range s.panels {
		p.close()
	}
	s.screens, s.panels = nil, nil
	_ = s.desk.exclude(context.Background(), nil)
}
