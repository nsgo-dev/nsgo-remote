package cursor

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// shownCursor reports the states a test sends it, and records that a done
// context stopped it.
type shownCursor struct {
	id      string
	lead    bool
	states  chan server.CursorState
	stopped atomic.Bool
}

func (c *shownCursor) Next(ctx context.Context) (server.CursorState, error) {
	select {
	case st := <-c.states:
		if ctx.Err() == nil {
			return st, nil
		}
	case <-ctx.Done():
	}
	c.stopped.Store(true)
	return server.CursorState{}, ctx.Err()
}

type cursorRig struct {
	mu     sync.Mutex
	opened []*shownCursor
	sel    *display.Selector
	shown  *Shown
}

func newCursorRig() *cursorRig {
	// b is a 1× display beside the 2× a, so the picture of all is at a's
	// two pixels a unit and b's pixels land at twice their size.
	list := []display.Info{
		{ID: "a", Primary: true, Bounds: display.Rect{W: 100, H: 50}, Width: 200, Height: 100},
		{ID: "b", Bounds: display.Rect{X: 100, W: 50, H: 50}, Width: 50, Height: 50},
	}
	r := &cursorRig{}
	r.sel = display.NewSelector(func() ([]display.Info, error) { return list, nil })
	r.shown = NewShown(r.sel, func(id string, lead bool) (server.Cursor, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		c := &shownCursor{id: id, lead: lead, states: make(chan server.CursorState, 8)}
		r.opened = append(r.opened, c)
		return c, nil
	})
	return r
}

func (r *cursorRig) cursor(t *testing.T, id string, after int) *shownCursor {
	t.Helper()
	for range 500 {
		r.mu.Lock()
		for i := len(r.opened) - 1; i >= after; i-- {
			if c := r.opened[i]; c.id == id && !c.stopped.Load() {
				r.mu.Unlock()
				return c
			}
		}
		r.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no cursor of %q opened", id)
	return nil
}

func (r *cursorRig) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.opened)
}

func (r *cursorRig) next(t *testing.T, ctx context.Context) chan server.CursorState {
	out := make(chan server.CursorState, 1)
	go func() {
		st, _ := r.shown.Next(ctx)
		out <- st
	}()
	return out
}

func get(t *testing.T, c chan server.CursorState) server.CursorState {
	t.Helper()
	select {
	case st := <-c:
		return st
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
		return server.CursorState{}
	}
}

func TestShownCursorSwitches(t *testing.T) {
	r := newCursorRig()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := r.next(t, ctx)
	a := r.cursor(t, "", 0)
	a.states <- server.CursorState{X: 5, Y: 6, Visible: true}
	if st := get(t, got); st.X != 5 || st.Y != 6 || !st.Visible {
		t.Errorf("a's state %+v", st)
	}
	n := r.count()
	got = r.next(t, ctx)
	time.Sleep(10 * time.Millisecond)
	r.sel.Show("b")
	shape := &server.CursorShape{Width: 1, Height: 1, Pixels: make([]byte, 4)}
	r.cursor(t, "b", n).states <- server.CursorState{Shape: shape, X: 1, Y: 2}
	if st := get(t, got); st.Shape != shape || st.X != 1 {
		t.Errorf("b's first state %+v, want its shape", st)
	}
	if !a.stopped.Load() {
		t.Error("switching left a's cursor running")
	}
}

func TestShownCursorAll(t *testing.T) {
	r := newCursorRig()
	r.sel.Show(display.AllDisplays)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := r.next(t, ctx)
	a, b := r.cursor(t, "a", 0), r.cursor(t, "b", 0)
	if !a.lead || b.lead {
		t.Errorf("leads: a %v, b %v", a.lead, b.lead)
	}
	arrow := &server.CursorShape{Width: 2, Height: 2, Pixels: make([]byte, 16)}
	a.states <- server.CursorState{Shape: arrow, X: 10, Y: 20, Visible: true}
	if st := get(t, got); st.Shape != arrow || st.X != 10 || st.Y != 20 || !st.Visible {
		t.Errorf("on a: %+v", st)
	}
	// b, hidden, reports a shape: nothing shows.
	ibeam := &server.CursorShape{Width: 1, Height: 3, Pixels: make([]byte, 12)}
	b.states <- server.CursorState{Shape: ibeam}
	got = r.next(t, ctx)
	select {
	case st := <-got:
		t.Fatalf("a hidden display's cursor reported %+v", st)
	case <-time.After(30 * time.Millisecond):
	}
	// The cursor crosses onto b: at b's place, scaled, with b's shape.
	a.states <- server.CursorState{X: 199, Y: 20}
	b.states <- server.CursorState{X: 10, Y: 5, Visible: true}
	var st server.CursorState
	for st = get(t, got); !st.Visible; st = get(t, got) {
		got = r.next(t, ctx)
	}
	if st.X != 220 || st.Y != 10 || st.Shape != ibeam {
		t.Errorf("on b: %+v, want 220,10 with b's shape", st)
	}
	// Off both: hidden.
	b.states <- server.CursorState{X: 0, Y: 0}
	if st := get(t, r.next(t, ctx)); st.Visible {
		t.Errorf("off both: %+v", st)
	}
	n := r.count()
	r.sel.Show("a")
	got = r.next(t, ctx)
	r.cursor(t, "a", n).states <- server.CursorState{X: 1, Visible: true}
	get(t, got)
	if !a.stopped.Load() || !b.stopped.Load() {
		t.Errorf("leaving all: a stopped %v, b %v", a.stopped.Load(), b.stopped.Load())
	}
	if ids := []string{r.opened[0].id, r.opened[1].id, r.opened[2].id}; !slices.Equal(ids, []string{"a", "b", "a"}) {
		t.Errorf("opened %q", ids)
	}
}
