package capture

import (
	"context"
	"fmt"
	"image"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// solid returns a w × h BGRA frame of one color.
func solid(w, h int, b, g, r byte) *Frame {
	data := make([]byte, w*h*4)
	for i := 0; i < len(data); i += 4 {
		data[i], data[i+1], data[i+2], data[i+3] = b, g, r, 255
	}
	return NewFrame(codec.Frame{Format: codec.BGRA, Width: w, Height: h, Data: data, Stride: w * 4}, time.Now(), nil)
}

func pixel(f codec.Frame, x, y int) [3]byte {
	if f.Format == codec.NV12 {
		uv, us := uvPlane(f)
		i := y/2*us + x/2*2
		b, g, r := toRGB(f.Data[y*stride(f)+x], uv[i], uv[i+1])
		return [3]byte{b, g, r}
	}
	i := y*stride(f) + x*4
	return [3]byte{f.Data[i], f.Data[i+1], f.Data[i+2]}
}

func near(a, b [3]byte) bool {
	for i := range a {
		if d := int(a[i]) - int(b[i]); d < -3 || d > 3 {
			return false
		}
	}
	return true
}

func TestDrawFrame(t *testing.T) {
	src := solid(4, 2, 10, 20, 30)
	// A second color on the right half, to see the scaling pick pixels.
	for y := range 2 {
		for x := 2; x < 4; x++ {
			copy(src.Data[y*16+x*4:], []byte{200, 100, 50})
		}
	}
	for _, format := range []codec.PixelFormat{codec.BGRA, codec.NV12} {
		dst := newCanvas(format, 16, 8)
		dst.draw(src.Frame, image.Rect(4, 2, 12, 6)) // twice the size
		for _, c := range []struct {
			x, y int
			want [3]byte
		}{
			{4, 2, [3]byte{10, 20, 30}},
			{7, 5, [3]byte{10, 20, 30}},
			{8, 2, [3]byte{200, 100, 50}},
			{11, 5, [3]byte{200, 100, 50}},
			{3, 2, [3]byte{0, 0, 0}},
			{12, 6, [3]byte{0, 0, 0}},
		} {
			if got := pixel(dst.Frame, c.x, c.y); !near(got, c.want) {
				t.Errorf("%v: %d,%d is %v, want %v", format, c.x, c.y, got, c.want)
			}
		}
		// NV12 into either: an NV12 copy of dst drawn into BGRA at half size.
		back := newCanvas(codec.BGRA, 8, 4)
		back.draw(dst.Frame, image.Rect(0, 0, 8, 4))
		if got := pixel(back.Frame, 2, 1); !near(got, [3]byte{10, 20, 30}) {
			t.Errorf("%v drawn into BGRA: %v", format, got)
		}
		if got := pixel(back.Frame, 4, 1); !near(got, [3]byte{200, 100, 50}) {
			t.Errorf("%v drawn into BGRA: %v", format, got)
		}
	}
}

// shownCapturer delivers the frames a test sends it, and records that a
// done context stopped it.
type shownCapturer struct {
	id      string
	lead    bool
	frames  chan *Frame
	stopped atomic.Bool
}

func (c *shownCapturer) Next(ctx context.Context) (server.Frame, error) {
	select {
	case f := <-c.frames:
		if ctx.Err() == nil {
			return f, nil
		}
	case <-ctx.Done():
	}
	c.stopped.Store(true)
	return nil, ctx.Err()
}

// rig is a selector over displays a test changes and the capturers a Shown
// opened on it.
type rig struct {
	mu     sync.Mutex
	list   []display.Info
	opened []*shownCapturer
	sel    *display.Selector
	shown  *Shown
}

func newRig() *rig {
	r := &rig{list: []display.Info{
		{ID: "a", Primary: true, Bounds: display.Rect{X: 0, Y: 0, W: 8, H: 4}, Width: 8, Height: 4},
		{ID: "b", Bounds: display.Rect{X: 8, Y: 2, W: 4, H: 2}, Width: 4, Height: 2},
	}}
	r.sel = display.NewSelector(func() ([]display.Info, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return slices.Clone(r.list), nil
	})
	r.shown = NewShown(r.sel, func(id string, lead bool) (server.Capturer, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		c := &shownCapturer{id: id, lead: lead, frames: make(chan *Frame, 4)}
		r.opened = append(r.opened, c)
		return c, nil
	})
	return r
}

// capturer returns the newest capturer opened of display id, waiting for
// it.
func (r *rig) capturer(t *testing.T, id string) *shownCapturer {
	t.Helper()
	return r.capturerAfter(t, id, 0)
}

// capturerAfter returns a capturer of display id opened after the first n,
// waiting for it.
func (r *rig) capturerAfter(t *testing.T, id string, n int) *shownCapturer {
	t.Helper()
	for range 500 {
		r.mu.Lock()
		for i := len(r.opened) - 1; i >= n; i-- {
			if c := r.opened[i]; c.id == id && !c.stopped.Load() {
				r.mu.Unlock()
				return c
			}
		}
		r.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no capturer of %q opened", id)
	return nil
}

type result struct {
	f   *Frame
	err error
}

func (r *rig) next(ctx context.Context) chan result {
	out := make(chan result, 1)
	go func() {
		f, err := r.shown.Next(ctx)
		fr, _ := f.(*Frame)
		out <- result{fr, err}
	}()
	return out
}

func wait(t *testing.T, c chan result) result {
	t.Helper()
	select {
	case r := <-c:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
		return result{}
	}
}

func TestShownSwitches(t *testing.T) {
	r := newRig()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := r.next(ctx)
	a := r.capturer(t, "")
	if !a.lead {
		t.Error("the one display shown is not the lead")
	}
	want := solid(8, 4, 1, 2, 3)
	a.frames <- want
	if res := wait(t, got); res.f != want {
		t.Fatalf("got %+v, want the display's own frame", res)
	}

	// Switching while Next waits stops a and opens b.
	got = r.next(ctx)
	time.Sleep(10 * time.Millisecond)
	if err := r.sel.Show("b"); err != nil {
		t.Fatal(err)
	}
	b := r.capturer(t, "b")
	b.frames <- solid(4, 2, 4, 5, 6)
	if res := wait(t, got); res.err != nil || res.f.Width != 4 {
		t.Fatalf("after switching: %+v", res)
	}
	if !a.stopped.Load() {
		t.Error("switching left a capturing")
	}
	cancel()
	if res := wait(t, r.next(ctx)); res.err == nil {
		t.Error("Next with a done context returned a frame")
	}
	if !b.stopped.Load() {
		t.Error("the session's end left b capturing")
	}
}

func TestShownAll(t *testing.T) {
	r := newRig()
	r.sel.Show(display.AllDisplays)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := r.next(ctx)
	a, b := r.capturer(t, "a"), r.capturer(t, "b")
	if !a.lead || b.lead {
		t.Errorf("leads: a %v, b %v, want only the first", a.lead, b.lead)
	}
	a.frames <- solid(8, 4, 10, 20, 30)
	res := wait(t, got)
	if res.err != nil || res.f.Width != 12 || res.f.Height != 4 {
		t.Fatalf("the picture of all: %+v %dx%d", res, res.f.Width, res.f.Height)
	}
	if p := pixel(res.f.Frame, 1, 1); p != [3]byte{10, 20, 30} {
		t.Errorf("a's place shows %v", p)
	}
	res.f.Done()
	b.frames <- solid(4, 2, 40, 50, 60)
	res = wait(t, r.next(ctx))
	if p := pixel(res.f.Frame, 9, 3); p != [3]byte{40, 50, 60} {
		t.Errorf("b's place shows %v", p)
	}
	if p := pixel(res.f.Frame, 1, 1); p != [3]byte{10, 20, 30} {
		t.Errorf("a's place lost its picture: %v", p)
	}
	if p := pixel(res.f.Frame, 9, 0); p != [3]byte{} {
		t.Errorf("above b, where no display is: %v", p)
	}

	// A frame still held when the next is drawn keeps its pixels.
	a.frames <- solid(8, 4, 99, 99, 99)
	next := wait(t, r.next(ctx))
	if p := pixel(res.f.Frame, 1, 1); p != [3]byte{10, 20, 30} {
		t.Errorf("a held frame changed under its reader: %v", p)
	}
	if p := pixel(next.f.Frame, 1, 1); p != [3]byte{99, 99, 99} {
		t.Errorf("the next frame: %v", p)
	}
	if len(next.f.Data) > 0 && &next.f.Data[0] == &res.f.Data[0] {
		t.Error("the next frame shares a held frame's pixels")
	}
	// The held frame's buffer takes its turn once it is done.
	first := &res.f.Data[0]
	res.f.Done()
	b.frames <- solid(4, 2, 70, 80, 90)
	third := wait(t, r.next(ctx))
	if &third.f.Data[0] != first {
		t.Error("a frame that is done leaves its buffer unused")
	}
	if a, b := pixel(third.f.Frame, 1, 1), pixel(third.f.Frame, 9, 3); a != [3]byte{99, 99, 99} || b != [3]byte{70, 80, 90} {
		t.Errorf("the picture after: a %v, b %v", a, b)
	}
	next.f.Done()
	third.f.Done()

	// Back to one display: every capturer of all stops.
	r.mu.Lock()
	n := len(r.opened)
	r.mu.Unlock()
	r.sel.Show("b")
	got = r.next(ctx)
	r.capturerAfter(t, "b", n).frames <- solid(4, 2, 1, 1, 1)
	wait(t, got)
	if !a.stopped.Load() || !b.stopped.Load() {
		t.Errorf("stopped: a %v, b %v", a.stopped.Load(), b.stopped.Load())
	}
}

func TestShownAllFollowsTheDisplays(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the relayout check")
	}
	r := newRig()
	r.sel.Show(display.AllDisplays)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := r.next(ctx)
	r.capturer(t, "a").frames <- solid(8, 4, 1, 1, 1)
	wait(t, got)
	// b goes away: the picture becomes a's alone.
	r.mu.Lock()
	r.list = r.list[:1]
	r.mu.Unlock()
	got = r.next(ctx)
	for range 3 {
		select {
		case res := <-got:
			if res.err != nil || res.f.Width != 8 || res.f.Height != 4 {
				t.Fatalf("after b went away: %+v", res)
			}
			return
		case <-time.After(relayoutEvery):
			r.mu.Lock()
			for _, c := range r.opened {
				if c.id == "a" && !c.stopped.Load() {
					select {
					case c.frames <- solid(8, 4, 2, 2, 2):
					default:
					}
				}
			}
			r.mu.Unlock()
		}
	}
	t.Fatal("the picture never followed the displays")
}

func TestShownFails(t *testing.T) {
	sel := display.NewSelector(func() ([]display.Info, error) {
		return []display.Info{{ID: "a", Primary: true, Width: 8, Height: 4, Bounds: display.Rect{W: 8, H: 4}}}, nil
	})
	c := NewShown(sel, func(id string, lead bool) (server.Capturer, error) {
		return nil, fmt.Errorf("no capture of %q", id)
	})
	if _, err := c.Next(context.Background()); err == nil {
		t.Error("a capturer that failed to open gave a frame")
	}
}
