package cover

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeDesk is a computer whose displays, lock and lift key the tests set.
type fakeDesk struct {
	mu         sync.Mutex
	isLocked   bool
	isHeld     bool
	list       []screen
	up         []*fakePanel // on screen
	excluded   []panel
	watching   int
	notReady   error
	noWatch    error
	noExclude  error
	excludable func(p *fakePanel) bool // whether captures leave p out once asked
	opened     int
	stuck      chan struct{} // while set, the main thread does nothing until it closes
	slow       time.Duration // how long exclude takes, whatever its context
}

// onMain waits as a call on the main thread does.
func (d *fakeDesk) onMain() {
	d.mu.Lock()
	stuck := d.stuck
	d.mu.Unlock()
	if stuck != nil {
		<-stuck
	}
}

type fakePanel struct {
	desk   *fakeDesk
	screen screen
	dark   Text
}

func (d *fakeDesk) set(f func()) { d.mu.Lock(); defer d.mu.Unlock(); f() }

func (d *fakeDesk) ready() error { return d.notReady }
func (d *fakeDesk) locked() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.isLocked }
func (d *fakeDesk) held() bool   { d.mu.Lock(); defer d.mu.Unlock(); return d.isHeld }
func (d *fakeDesk) screens() []screen {
	d.onMain()
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.list)
}

func (d *fakeDesk) open(s screen) (panel, error) {
	d.onMain()
	d.mu.Lock()
	defer d.mu.Unlock()
	p := &fakePanel{desk: d, screen: s}
	d.up = append(d.up, p)
	d.opened++
	return p, nil
}

func (d *fakeDesk) exclude(_ context.Context, ps []panel) error {
	d.mu.Lock()
	slow := d.slow
	d.mu.Unlock()
	time.Sleep(slow)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.noExclude != nil && len(ps) > 0 {
		return d.noExclude
	}
	d.excluded = slices.Clone(ps)
	return nil
}

func (d *fakeDesk) watch() (func(), error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.noWatch != nil {
		return nil, d.noWatch
	}
	d.watching++
	return func() { d.set(func() { d.watching-- }) }, nil
}

func (p *fakePanel) seen(context.Context) (bool, error) {
	p.desk.mu.Lock()
	defer p.desk.mu.Unlock()
	return !slices.Contains(p.desk.excluded, panel(p)) || p.desk.excludable != nil && !p.desk.excludable(p), nil
}

func (p *fakePanel) darken(t Text) { p.desk.onMain(); p.desk.set(func() { p.dark = t }) }
func (p *fakePanel) raise()        { p.desk.onMain() }
func (p *fakePanel) close() {
	p.desk.onMain()
	p.desk.set(func() { p.desk.up = slices.DeleteFunc(p.desk.up, func(o *fakePanel) bool { return o == p }) })
}

// dark returns the displays covered, failing for a panel that captures show
// or that is not dark yet.
func (d *fakeDesk) dark(t *testing.T) []uint32 {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	ids := []uint32{}
	for _, p := range d.up {
		if p.dark.Line == "" || p.dark.Hint == "" || !slices.Contains(d.excluded, panel(p)) {
			t.Errorf("the panel over display %d is not a proven cover", p.screen.id)
		}
		ids = append(ids, p.screen.id)
	}
	slices.Sort(ids)
	return ids
}

func (d *fakeDesk) want(t *testing.T, ids ...uint32) {
	t.Helper()
	if got := d.dark(t); !slices.Equal(got, ids) {
		t.Errorf("%v at %v: displays %v are covered, want %v", t.Name(), time.Now().Format("05.000"), got, ids)
	}
}

func display(id uint32) screen { return screen{id: id, x: float64(id) * 100, width: 100, height: 60} }

// run runs f with a cover of a desk with displays 1 and 2, which f hides.
func run(t *testing.T, f func(t *testing.T, d *fakeDesk, c *Cover, ended chan error)) {
	synctest.Test(t, func(t *testing.T) {
		d := &fakeDesk{list: []screen{display(1), display(2)}}
		c := &Cover{desk: d, text: English}
		f(t, d, c, make(chan error, 1))
		time.Sleep(time.Second)
		if len(d.up) > 0 || len(d.excluded) > 0 || d.watching != 0 {
			t.Errorf("left behind: %d panels, %d left out, %d watching", len(d.up), len(d.excluded), d.watching)
		}
	})
}

func show(t *testing.T, c *Cover, ended chan error) (hide func()) {
	t.Helper()
	hide, err := c.Show(t.Context(), func(err error) { ended <- err })
	if err != nil {
		t.Fatal(err)
	}
	return hide
}

// press holds the lift key at the computer.
func (d *fakeDesk) press(for_ time.Duration) {
	d.set(func() { d.isHeld = true })
	time.Sleep(for_)
	d.set(func() { d.isHeld = false })
}

func TestShowAndHide(t *testing.T) {
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		hide := show(t, c, ended)
		d.want(t, 1, 2)
		time.Sleep(time.Minute)
		d.want(t, 1, 2)
		if d.opened != 2 {
			t.Errorf("%d panels were made for two displays", d.opened)
		}
		hide()
		d.want(t)
		time.Sleep(time.Second)
		if len(ended) > 0 {
			t.Error("a cover that was hidden said it ended")
		}
		again := show(t, c, ended)
		hide() // of a cover that is gone
		d.want(t, 1, 2)
		again()
	})
}

func TestLift(t *testing.T) {
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		show(t, c, ended)
		for range 2 {
			d.press(time.Second)
			time.Sleep(time.Second)
		}
		d.want(t, 1, 2)
		d.press(liftAfter + 2*tick)
		d.want(t)
		if err := <-ended; err != nil {
			t.Errorf("a lifted cover ended with %v", err)
		}
		hide := show(t, c, ended) // asked for again
		d.want(t, 1, 2)
		hide()
	})
}

// TestLiftWhileBusy lifts a cover while a new display's waits for the captures,
// and one that is not up yet.
func TestLiftWhileBusy(t *testing.T) {
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		show(t, c, ended)
		d.set(func() { d.slow = 10 * time.Second; d.list = append(d.list, display(3)) })
		time.Sleep(time.Second)
		d.press(liftAfter + 2*tick)
		if n := len(d.up); n > 0 {
			t.Errorf("%d panels are up after the key was held", n)
		}
		if err := <-ended; err != nil {
			t.Errorf("a lifted cover ended with %v", err)
		}
		d.set(func() { d.slow = 5 * time.Second })
		time.Sleep(20 * time.Second)

		go func() {
			time.Sleep(time.Second)
			d.press(2 * time.Second)
		}()
		show(t, c, ended)
		if err := <-ended; err != nil {
			t.Errorf("a cover lifted before it was up ended with %v", err)
		}
		time.Sleep(20 * time.Second)
		if d.opened != 6 {
			t.Errorf("%d panels were made, want 3 and 3", d.opened)
		}
	})
}

// TestSeveralRequests has two sessions ask for the cover: it stays until both
// hid it, in either order, and both hear of its end.
func TestSeveralRequests(t *testing.T) {
	for _, first := range []int{0, 1} {
		run(t, func(t *testing.T, d *fakeDesk, c *Cover, _ chan error) {
			ended := []chan error{make(chan error, 1), make(chan error, 1)}
			hide := []func(){show(t, c, ended[0]), show(t, c, ended[1])}
			if d.opened != 2 || d.watching != 1 {
				t.Errorf("%d panels and %d watches for two requests of one cover", d.opened, d.watching)
			}
			hide[first]()
			time.Sleep(time.Second)
			d.want(t, 1, 2)
			hide[first]() // again, as its end does
			d.want(t, 1, 2)
			hide[1-first]()
			d.want(t)

			hide[0], hide[1] = show(t, c, ended[0]), show(t, c, ended[1])
			d.press(2 * time.Second)
			d.want(t)
			for i := range ended {
				if err := <-ended[i]; err != nil {
					t.Errorf("request %d ended with %v", i, err)
				}
			}
			// One asks again; the other's end leaves that alone.
			hide[1-first] = show(t, c, ended[1-first])
			hide[first]()
			time.Sleep(time.Second)
			d.want(t, 1, 2)
			hide[1-first]()
			d.want(t)
			if len(ended[0])+len(ended[1]) > 0 {
				t.Error("a hidden cover said it ended")
			}
		})
	}
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		// The first gives up while the cover is on its way up for both.
		d.slow = time.Second
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		gaveUp := make(chan error)
		go func() {
			_, err := c.Show(ctx, func(error) { t.Error("a request given up heard of the end") })
			gaveUp <- err
		}()
		synctest.Wait()
		hide := show(t, c, ended)
		if err := <-gaveUp; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the request given up ended with %v", err)
		}
		d.want(t, 1, 2)
		hide()
		time.Sleep(time.Second)
	})
}

// TestStuck has the main thread stop answering: the cover's owner hears of it,
// so that the process can end.
func TestStuck(t *testing.T) {
	for _, how := range []string{"lifted", "hidden", "locked", "going up"} {
		t.Run(how, func(t *testing.T) {
			run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
				var stuck int
				c.OnStuck(func() { d.set(func() { stuck++ }) })
				release := make(chan struct{})
				freeze := func() { d.set(func() { d.stuck = release }) }
				hide := func() {}
				if how == "going up" {
					go func() {
						if _, err := c.Show(t.Context(), func(err error) { ended <- err }); err != nil {
							t.Error(err)
						}
					}()
					time.Sleep(settle / 2) // the panels show their marks
					freeze()
				} else {
					hide = show(t, c, ended)
					freeze()
				}
				if how == "locked" {
					d.set(func() { d.isLocked = true })
					time.Sleep(time.Second)
					d.set(func() { d.isLocked = false })
				}
				time.Sleep(time.Minute)
				if stuck != 0 {
					t.Error("stuck before the cover was to go")
				}
				start := time.Now()
				if how == "hidden" {
					hide()
				} else {
					d.press(2 * time.Second)
					if err := <-ended; !errors.Is(err, errStuck) {
						t.Errorf("the cover ended with %v, want %v", err, errStuck)
					}
				}
				synctest.Wait()
				if took := time.Since(start); stuck != 1 || took > liftAfter+2*tick+stuckAfter {
					t.Errorf("heard %d times that it is stuck, after %v", stuck, took)
				}
				if _, err := c.Show(t.Context(), nil); !errors.Is(err, errStuck) {
					t.Errorf("a cover beside a stuck one: %v", err)
				}
				close(release)
				time.Sleep(time.Second)
				d.set(func() { d.stuck = nil })
				show(t, c, ended)() // as before
			})
		})
	}
}

// TestStuckBeforeAnyPanel has the main thread stop answering before the first
// panel: nothing is over the displays, so the process need not end, and no
// panel comes later.
func TestStuckBeforeAnyPanel(t *testing.T) {
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		c.OnStuck(func() { t.Error("stuck without a panel") })
		release := make(chan struct{})
		d.set(func() { d.stuck = release })
		go func() {
			if _, err := c.Show(t.Context(), func(err error) { ended <- err }); err != nil {
				t.Error(err)
			}
		}()
		d.press(2 * time.Second)
		if err := <-ended; err != nil {
			t.Errorf("the cover ended with %v", err)
		}
		time.Sleep(time.Minute)
		close(release)
		time.Sleep(time.Second)
		if d.opened != 0 {
			t.Errorf("%d panels came after the lift", d.opened)
		}
	})
}

func TestNotPossible(t *testing.T) {
	for name, set := range map[string]func(d *fakeDesk){
		"no event loop":        func(d *fakeDesk) { d.notReady = errors.New("no") },
		"nobody could lift it": func(d *fakeDesk) { d.noWatch = errors.New("no") },
		"no way to exclude":    func(d *fakeDesk) { d.noExclude = errors.New("no") },
		"captures show it":     func(d *fakeDesk) { d.excludable = func(*fakePanel) bool { return false } },
		"one display shows it": func(d *fakeDesk) { d.excludable = func(p *fakePanel) bool { return p.screen.id == 1 } },
	} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
				set(d)
				if _, err := c.Show(t.Context(), func(err error) { ended <- err }); err == nil {
					t.Error("the cover went up")
				}
				d.want(t)
				time.Sleep(10 * time.Second)
				if len(ended) > 0 {
					t.Error("a cover that never went up said it ended")
				}
			})
		})
	}
}

func TestDisplaysChange(t *testing.T) {
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		defer show(t, c, ended)()
		d.set(func() { d.list = append(d.list, display(3)) })
		time.Sleep(time.Second)
		d.want(t, 1, 2, 3)
		if d.opened != 3 {
			t.Errorf("%d panels were made for three displays: the two before must stay up", d.opened)
		}
		d.set(func() { d.list = d.list[1:] })
		time.Sleep(time.Second)
		d.want(t, 2, 3)
		d.set(func() { d.list[0].width = 50 })
		time.Sleep(time.Second)
		d.want(t, 2, 3)
		if d.opened != 4 {
			t.Errorf("%d panels were made after a display changed its size, want one more", d.opened)
		}
		d.set(func() { d.list = nil }) // asleep
		time.Sleep(time.Minute)
		d.want(t)
		d.set(func() { d.list = []screen{display(1)} })
		time.Sleep(time.Second)
		d.want(t, 1)
		if len(ended) > 0 {
			t.Errorf("the cover ended: %v", <-ended)
		}
	})
}

func TestNewDisplayShowsTheCover(t *testing.T) {
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		show(t, c, ended)
		d.set(func() {
			d.excludable = func(p *fakePanel) bool { return p.screen.id != 3 }
			d.list = append(d.list, display(3))
		})
		time.Sleep(time.Second)
		d.want(t)
		if err := <-ended; !errors.Is(err, errSeen) {
			t.Errorf("the cover ended with %v, want %v", err, errSeen)
		}
	})
}

func TestDisplayThatTakesAWhile(t *testing.T) {
	for _, wait := range []time.Duration{3 * time.Second, time.Minute} {
		run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
			defer show(t, c, ended)()
			failed := errors.New("not listed")
			d.set(func() { d.noExclude = failed; d.list = append(d.list, display(3)) })
			time.Sleep(2 * time.Second)
			d.want(t, 1, 2) // those before stay covered meanwhile
			time.Sleep(wait - 2*time.Second)
			d.set(func() { d.noExclude = nil })
			time.Sleep(time.Second)
			if wait < fitGrace {
				d.want(t, 1, 2, 3)
				return
			}
			d.want(t)
			if err := <-ended; !errors.Is(err, failed) {
				t.Errorf("the cover ended with %v, want %v", err, failed)
			}
		})
	}
}

func TestLockScreen(t *testing.T) {
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		d.isLocked = true
		defer show(t, c, ended)()
		time.Sleep(time.Minute)
		d.want(t)
		d.set(func() { d.isLocked = false })
		time.Sleep(time.Second)
		d.want(t, 1, 2)
		d.set(func() { d.isLocked = true })
		time.Sleep(time.Second)
		d.want(t)
		d.set(func() { d.isLocked = false })
		time.Sleep(time.Second)
		d.want(t, 1, 2)
		if len(ended) > 0 {
			t.Errorf("the cover ended: %v", <-ended)
		}
	})
}
