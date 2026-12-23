package cursor

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
	"github.com/nsgo-dev/nsgo-remote/internal/rfb"
	"github.com/nsgo-dev/nsgo-remote/server"
)

var (
	cgEventCreate              func(source uintptr) uintptr
	cgEventGetLocation         func(event uintptr) macos.Point
	cgCursorIsVisible          func() bool
	cgsMainConnectionID        func() uint32
	cgsCurrentCursorSeed       func() int32
	cgsGetGlobalCursorDataSize func(cid uint32, size *int32) int32
	cgsGetGlobalCursorData     func(cid uint32, data *byte, size, rowBytes *int32, rect *macos.Rect, hotspot *macos.Point, depth, comps, bpc *int32) int32

	loadOnce sync.Once
	loadErr  error
)

func load() error {
	loadOnce.Do(func() {
		if loadErr = macos.Load(); loadErr != nil {
			return
		}
		loadErr = macos.Bind(macos.CoreGraphics, map[string]any{
			"CGEventCreate":              &cgEventCreate,
			"CGEventGetLocation":         &cgEventGetLocation,
			"CGCursorIsVisible":          &cgCursorIsVisible,
			"CGSMainConnectionID":        &cgsMainConnectionID,
			"CGSCurrentCursorSeed":       &cgsCurrentCursorSeed,
			"CGSGetGlobalCursorDataSize": &cgsGetGlobalCursorDataSize,
			"CGSGetGlobalCursorData":     &cgsGetGlobalCursorData,
		}, nil)
	})
	return loadErr
}

const (
	// pollInterval is how often the cursor's position and shape are sampled
	// while a session runs (~60 Hz).
	pollInterval = 16 * time.Millisecond
	// displayRefreshInterval is how often the main display's bounds and pixel
	// size are re-queried so CGDisplayCopyDisplayMode is not called 60 times
	// a second.
	displayRefreshInterval = 150 * time.Millisecond
)

type macCursor struct {
	// display is the UUID of the display followed, the main one for "".
	display     string
	mu          sync.Mutex
	cid         uint32
	sent        bool
	lastX       int
	lastY       int
	lastVis     bool
	seed        int32
	rawBuf      []byte
	dispChecked time.Time
	dispBounds  macos.Rect
	dispW       int
	dispH       int
	bridge      *rfb.Bridge
	sampleFn    func() (server.CursorState, bool) // test hook
}

// New returns the macOS cursor backend, which reads the global cursor's
// position, visibility and bitmap shape via CoreGraphics.
func New() (server.Cursor, error) {
	return NewWithBridge(nil)
}

// NewWithBridge returns the macOS cursor backend paired with a shared loopback
// RFB bridge used while the screen is locked.
func NewWithBridge(bridge *rfb.Bridge) (server.Cursor, error) {
	if err := load(); err != nil {
		return nil, err
	}
	return &macCursor{cid: cgsMainConnectionID(), bridge: bridge}, nil
}

// NewDisplay returns the cursor over display id, by its UUID or the main
// display for "", in its pixels, with bridge for the locked screen when
// set.
func NewDisplay(bridge *rfb.Bridge, id string) (server.Cursor, error) {
	if err := load(); err != nil {
		return nil, err
	}
	return &macCursor{cid: cgsMainConnectionID(), bridge: bridge, display: id}, nil
}

// Next returns the cursor's state once its position, visibility or shape
// changes, or when ctx is done. While locked, it forwards RFB cursor updates
// from the shared bridge and resumes CoreGraphics cursor polling on unlock.
func (c *macCursor) Next(ctx context.Context) (server.CursorState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		if err := ctx.Err(); err != nil {
			c.sent = false
			return server.CursorState{}, err
		}

		if c.bridge != nil {
			stateCh := c.bridge.StateChanged()
			if cli := c.bridge.Client(); cli != nil {
				st, ok, err := cli.NextCursor(ctx, stateCh)
				if ok {
					c.sent = false
					return st, nil
				}
				if ctx.Err() != nil {
					c.sent = false
					return server.CursorState{}, ctx.Err()
				}
				// Bridge deactivated or RFB connection closed; re-check state.
				c.sent = false
				if err != nil {
					select {
					case <-stateCh:
					case <-ticker.C:
					case <-ctx.Done():
						return server.CursorState{}, ctx.Err()
					}
				}
				continue
			}
			if c.bridge.IsLocked() {
				c.sent = false
				select {
				case <-stateCh:
				case <-ticker.C:
				case <-ctx.Done():
					return server.CursorState{}, ctx.Err()
				}
				continue
			}
		}

		if st, ok := c.nextSample(); ok {
			return st, nil
		}

		var stateCh <-chan struct{}
		if c.bridge != nil {
			stateCh = c.bridge.StateChanged()
		}
		select {
		case <-ctx.Done():
			// Reset so the next session receives the initial cursor shape
			// and position immediately.
			c.sent = false
			return server.CursorState{}, ctx.Err()
		case <-stateCh:
		case <-ticker.C:
			if c.bridge != nil && (c.bridge.Client() != nil || c.bridge.IsLocked()) {
				continue
			}
			if st, ok := c.nextSample(); ok {
				return st, nil
			}
		}
	}
}

func (c *macCursor) nextSample() (server.CursorState, bool) {
	if c.sampleFn != nil {
		return c.sampleFn()
	}
	return c.sample()
}

func (c *macCursor) sample() (server.CursorState, bool) {
	x, y, onMain := c.cursorPixelPos()
	visible := onMain && cgCursorIsVisible()
	seed := cgsCurrentCursorSeed()

	shapeChanged := !c.sent || seed != c.seed
	posChanged := !c.sent || x != c.lastX || y != c.lastY || visible != c.lastVis
	if !shapeChanged && !posChanged {
		return server.CursorState{}, false
	}

	var shape *server.CursorShape
	if shapeChanged {
		if sh := c.readShape(); sh != nil {
			shape = sh
			c.seed = seed
		} else if !c.sent {
			c.seed = seed
		}
	}

	c.sent = true
	c.lastX, c.lastY, c.lastVis = x, y, visible
	return server.CursorState{
		Shape:   shape,
		X:       x,
		Y:       y,
		Visible: visible,
	}, true
}

// cursorPixelPos returns the cursor's position in the display's physical
// pixels and whether it lies inside the display.
func (c *macCursor) cursorPixelPos() (x, y int, onMain bool) {
	ev := cgEventCreate(0)
	if ev == 0 {
		return 0, 0, false
	}
	pt := cgEventGetLocation(ev)
	macos.CFRelease(ev)

	now := time.Now()
	if c.dispW <= 0 || now.Sub(c.dispChecked) >= displayRefreshInterval {
		c.dispBounds, c.dispW, c.dispH = macos.Rect{}, 0, 0
		if id, ok := display.DisplayID(c.display); ok {
			c.dispBounds = macos.CGDisplayBounds(id)
			c.dispW, c.dispH = macos.PixelSize(id)
		}
		c.dispChecked = now
	}
	return pointToPixel(pt, c.dispBounds, c.dispW, c.dispH)
}

func pointToPixel(pt macos.Point, bounds macos.Rect, pixelW, pixelH int) (x, y int, inside bool) {
	if bounds.Size.Width <= 0 || bounds.Size.Height <= 0 || pixelW <= 0 || pixelH <= 0 {
		return 0, 0, false
	}
	rx := pt.X - bounds.Origin.X
	ry := pt.Y - bounds.Origin.Y
	inside = rx >= 0 && rx < bounds.Size.Width && ry >= 0 && ry < bounds.Size.Height
	px := int(math.Round(rx * float64(pixelW) / bounds.Size.Width))
	py := int(math.Round(ry * float64(pixelH) / bounds.Size.Height))
	px = max(0, min(px, pixelW-1))
	py = max(0, min(py, pixelH-1))
	return px, py, inside
}

func (c *macCursor) readShape() *server.CursorShape {
	var size int32
	if cgsGetGlobalCursorDataSize(c.cid, &size) != 0 || size <= 0 {
		return nil
	}
	if cap(c.rawBuf) < int(size) {
		c.rawBuf = make([]byte, size)
	}
	buf := c.rawBuf[:size]

	var (
		gotSize  = size
		rowBytes int32
		rect     macos.Rect
		hotspot  macos.Point
		depth    int32
		comps    int32
		bpc      int32
	)
	if cgsGetGlobalCursorData(c.cid, &buf[0], &gotSize, &rowBytes, &rect, &hotspot, &depth, &comps, &bpc) != 0 {
		return nil
	}
	w := int(math.Round(rect.Size.Width))
	h := int(math.Round(rect.Size.Height))
	if w <= 0 || h <= 0 || comps != 4 || bpc != 8 || int(rowBytes) < w*4 || int(gotSize) < int(rowBytes)*h {
		return nil
	}
	pixels := premulBGRAToStraightRGBA(buf[:gotSize], w, h, int(rowBytes))
	hotX := max(0, min(int(math.Round(hotspot.X)), w-1))
	hotY := max(0, min(int(math.Round(hotspot.Y)), h-1))
	return &server.CursorShape{
		Width:  w,
		Height: h,
		HotX:   hotX,
		HotY:   hotY,
		Pixels: pixels,
	}
}

// premulBGRAToStraightRGBA converts macOS's premultiplied BGRA cursor rows
// into tightly packed straight RGBA rows.
func premulBGRAToStraightRGBA(src []byte, w, h, rowBytes int) []byte {
	dst := make([]byte, w*h*4)
	for y := range h {
		sRow := src[y*rowBytes : y*rowBytes+w*4]
		dRow := dst[y*w*4 : (y+1)*w*4]
		for x := range w {
			si := x * 4
			b, g, r, a := sRow[si], sRow[si+1], sRow[si+2], sRow[si+3]
			switch a {
			case 0:
				// dst is already zeroed.
			case 255:
				dRow[si], dRow[si+1], dRow[si+2], dRow[si+3] = r, g, b, 255
			default:
				ai := int(a)
				half := ai / 2
				dRow[si] = byte(min(255, (int(r)*255+half)/ai))
				dRow[si+1] = byte(min(255, (int(g)*255+half)/ai))
				dRow[si+2] = byte(min(255, (int(b)*255+half)/ai))
				dRow[si+3] = a
			}
		}
	}
	return dst
}
