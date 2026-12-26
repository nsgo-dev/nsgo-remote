package capture

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/ebitengine/purego/objc"
	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

// excluded are the windows every capture leaves out. mu is read-locked while
// a capture starts, so a change misses none.
var excluded leftOut

type leftOut struct {
	mu     sync.RWMutex
	ids    []uint32 // Exclude's
	others []uint32 // the covers of other processes
}

func (l *leftOut) all() []uint32 { return slices.Concat(l.ids, l.others) }

// Exclude has every capture of this process, running or yet to start, leave
// out the windows by their CGWindowIDs, and else only the covers of other
// processes. Those new to it must be on screen. After an error a capture may still show them.
func Exclude(ctx context.Context, windows []uint32) error {
	excluded.mu.Lock()
	defer excluded.mu.Unlock()
	// One left out before that is not listed now is no longer on screen.
	added := slices.DeleteFunc(slices.Clone(windows), func(id uint32) bool { return slices.Contains(excluded.ids, id) })
	excluded.ids = slices.Clone(windows)
	return refilterLocked(ctx, added)
}

// refilterLocked has the running captures leave out what excluded, which is
// locked, says now. Those added to it must be on screen.
func refilterLocked(ctx context.Context, added []uint32) error {
	if err := load(); err != nil {
		return err
	}
	windows := excluded.all()
	delegatesMu.RLock()
	running := make([]*macCapturer, 0, len(delegates))
	for _, c := range delegates {
		running = append(running, c)
	}
	delegatesMu.RUnlock()
	if len(windows) == 0 && len(running) == 0 {
		return nil
	}
	content, missing, err := shareable(ctx, added)
	if err != nil {
		return err
	}
	defer objc.Send[struct{}](content, selRelease)
	if missing > 0 {
		return fmt.Errorf("capture: ScreenCaptureKit does not list %d of the windows to leave out", missing)
	}
	var errs []error
	for _, c := range running {
		errs = append(errs, c.refilter(ctx, content, windows))
	}
	return errors.Join(errs...)
}

// refilter has c's running stream leave out windows. It holds c's lock only to
// read the stream, which it keeps from going meanwhile.
func (c *macCapturer) refilter(ctx context.Context, content objc.ID, windows []uint32) error {
	c.mu.Lock()
	stream, dispID := c.stream, c.dispID
	if !c.running || stream == 0 {
		c.mu.Unlock()
		return nil
	}
	objc.Send[objc.ID](stream, selRetain)
	c.mu.Unlock()
	defer objc.Send[struct{}](stream, selRelease)

	disp, found := scDisplay(content, dispID)
	if !found {
		return nil // its display is gone, and its stream ends
	}
	filter := displayFilter(content, disp, windows)
	if filter == 0 {
		return errors.New("capture: failed to create SCContentFilter")
	}
	defer objc.Send[struct{}](filter, selRelease)
	err := callWithErrorBlock(ctx, func(blk objc.Block) {
		objc.Send[struct{}](stream, selUpdateFilter, filter, blk)
	})
	c.mu.Lock()
	stopped := c.stream != stream
	c.mu.Unlock()
	if stopped {
		return nil // it stopped meanwhile and starts with the windows left out
	}
	return err
}

// displayFilter returns a filter of disp without windows, which the caller
// releases.
func displayFilter(content, disp objc.ID, windows []uint32) objc.ID {
	out := objc.Send[objc.ID](objc.ID(objc.GetClass("NSMutableArray")), selArray)
	for _, w := range scWindows(content, windows) {
		objc.Send[struct{}](out, selAddObject, w)
	}
	filter := objc.Send[objc.ID](objc.ID(objc.GetClass("SCContentFilter")), selAlloc)
	return objc.Send[objc.ID](filter, selInitWithDisplay, disp, out)
}

// scWindows returns content's windows with ids.
func scWindows(content objc.ID, ids []uint32) []objc.ID {
	if len(ids) == 0 {
		return nil
	}
	var out []objc.ID
	windows := objc.Send[objc.ID](content, selWindows)
	for i := range objc.Send[uint](windows, selCount) {
		w := objc.Send[objc.ID](windows, selObjectAtIndex, i)
		if slices.Contains(ids, objc.Send[uint32](w, selWindowID)) {
			out = append(out, w)
		}
	}
	return out
}

// patch is a square of a display, in points from its top left, captured as
// side × side pixels.
type patch struct {
	display uint32
	at      macos.Rect
	side    int
}

// Patch returns points × points of display at x, y from its top left, as
// captures see them: tight BGRA rows of side × side of its pixels.
func Patch(ctx context.Context, display uint32, x, y float64, points int) (bgra []byte, side int, err error) {
	if err := load(); err != nil {
		return nil, 0, err
	}
	side = points
	if w := macos.CGDisplayBounds(display).Size.Width; w > 0 {
		pixels, _ := macos.PixelSize(display)
		side = max(points, int(float64(points*pixels)/w)&^1)
	}
	at := macos.Rect{Origin: macos.Point{X: x, Y: y}}
	at.Size.Width, at.Size.Height = float64(points), float64(points)
	c := &macCapturer{ready: make(chan struct{}, 1), patch: &patch{display: display, at: at, side: side}}
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		c.stop()
	}()
	f, err := c.Next(ctx)
	if err != nil {
		return nil, 0, err
	}
	frame := f.(*Frame)
	defer frame.Done()
	if frame.Format != codec.BGRA || frame.Width != side || frame.Height != side {
		return nil, 0, errors.New("capture: the patch came in another shape")
	}
	out := make([]byte, 0, side*side*4)
	for y := range side {
		out = append(out, frame.Data[y*frame.Stride:][:side*4]...)
	}
	return out, side, nil
}
