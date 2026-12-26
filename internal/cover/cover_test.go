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
}

type fakePanel struct {
	desk   *fakeDesk
	screen screen
	dark   Text
}

func (d *fakeDesk) set(f func()) { d.mu.Lock(); defer d.mu.Unlock(); f() }

func (d *fakeDesk) ready() error      { return d.notReady }
func (d *fakeDesk) locked() bool      { d.mu.Lock(); defer d.mu.Unlock(); return d.isLocked }
func (d *fakeDesk) held() bool        { d.mu.Lock(); defer d.mu.Unlock(); return d.isHeld }
func (d *fakeDesk) screens() []screen { d.mu.Lock(); defer d.mu.Unlock(); return slices.Clone(d.list) }

func (d *fakeDesk) open(s screen) (panel, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := &fakePanel{desk: d, screen: s}
	d.up = append(d.up, p)
	d.opened++
	return p, nil
}

func (d *fakeDesk) exclude(_ context.Context, ps []panel) error {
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

func (p *fakePanel) darken(t Text) { p.desk.set(func() { p.dark = t }) }
func (p *fakePanel) raise()        {}
func (p *fakePanel) close() {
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

// run runs f with a cover of a desk with displays 1 and 2.
func run(t *testing.T, f func(t *testing.T, d *fakeDesk, c *Cover, ended chan error)) {
	synctest.Test(t, func(t *testing.T) {
		d := &fakeDesk{list: []screen{display(1), display(2)}}
		c := &Cover{desk: d, text: English}
		f(t, d, c, make(chan error, 1))
		c.Hide()
		if len(d.up) > 0 || len(d.excluded) > 0 || d.watching != 0 {
			t.Errorf("left behind: %d panels, %d left out, %d watching", len(d.up), len(d.excluded), d.watching)
		}
	})
}

func show(t *testing.T, c *Cover, ended chan error) {
	t.Helper()
	if err := c.Show(t.Context(), func(err error) { ended <- err }); err != nil {
		t.Fatal(err)
	}
}

func TestShowAndHide(t *testing.T) {
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		show(t, c, ended)
		d.want(t, 1, 2)
		time.Sleep(time.Minute)
		d.want(t, 1, 2)
		if d.opened != 2 {
			t.Errorf("%d panels were made for two displays", d.opened)
		}
		c.Hide()
		d.want(t)
		time.Sleep(time.Second)
		if len(ended) > 0 {
			t.Error("a cover that was hidden said it ended")
		}
		show(t, c, ended)
		d.want(t, 1, 2)
	})
}

func TestLift(t *testing.T) {
	run(t, func(t *testing.T, d *fakeDesk, c *Cover, ended chan error) {
		show(t, c, ended)
		press := func(for_ time.Duration) {
			d.set(func() { d.isHeld = true })
			time.Sleep(for_)
			d.set(func() { d.isHeld = false })
			time.Sleep(time.Second)
		}
		press(time.Second)
		press(time.Second)
		d.want(t, 1, 2)
		press(2 * time.Second)
		d.want(t)
		if err := <-ended; err != nil {
			t.Errorf("a lifted cover ended with %v", err)
		}
		show(t, c, ended) // asked for again
		d.want(t, 1, 2)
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
				if err := c.Show(t.Context(), func(err error) { ended <- err }); err == nil {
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
		show(t, c, ended)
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
			show(t, c, ended)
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
		show(t, c, ended)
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
