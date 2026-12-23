package cursor

import (
	"context"
	"syscall"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/windows"
	"github.com/nsgo-dev/nsgo-remote/server"
)

var (
	gdi32 = syscall.NewLazyDLL("gdi32.dll")

	getCursorInfo = windows.User32.NewProc("GetCursorInfo")
	getIconInfo   = windows.User32.NewProc("GetIconInfo")
	loadCursor    = windows.User32.NewProc("LoadCursorW")
	getDC         = windows.User32.NewProc("GetDC")
	releaseDC     = windows.User32.NewProc("ReleaseDC")
	getObject     = gdi32.NewProc("GetObjectW")
	getDIBits     = gdi32.NewProc("GetDIBits")
	deleteObject  = gdi32.NewProc("DeleteObject")
)

const (
	// pollInterval is how often the cursor is sampled while a session runs,
	// about 60 times a second; Windows tells no one else when it moves.
	pollInterval = 16 * time.Millisecond
	// desktopCheckInterval is how often the cursor worker checks for active
	// desktop switches even while GetCursorInfo continues to succeed.
	desktopCheckInterval = 250 * time.Millisecond
)

const (
	cursorShowing    = 0x1 // CURSOR_SHOWING
	cursorSuppressed = 0x2 // CURSOR_SUPPRESSED
	idcArrow         = 32512
)

type cursorInfo struct {
	size   uint32
	flags  uint32
	cursor uintptr
	x, y   int32
}

type iconInfo struct {
	icon        int32
	hotX, hotY  uint32
	mask, color uintptr
}

type bitmap struct {
	kind, width, height, widthBytes int32
	planes, bitsPixel               uint16
	bits                            uintptr
}

type bitmapInfoHeader struct {
	size                        uint32
	width, height               int32
	planes, bitCount            uint16
	compression, sizeImage      uint32
	xPerMeter, yPerMeter        int32
	colorsUsed, colorsImportant uint32
}

type winCursor struct {
	// display is the ID of the display followed, as display.List names it,
	// the primary one for "", and bounds its place on the desktop as last
	// listed.
	display  string
	bounds   [4]int
	boundsAt time.Time

	sent    bool
	handle  uintptr
	x, y    int
	visible bool

	worker        *windows.DesktopThread
	lastDeskCheck time.Time

	// Hooks for unit tests; nil uses the Win32 calls.
	cursorInfoFn    func() (cursorInfo, bool)
	screenSizeFn    func() (int, int)
	loadArrowFn     func() uintptr
	readShapeFn     func(uintptr) *server.CursorShape
	attachDesktopFn func() (string, bool, error)
	nowFn           func() time.Time
}

// New returns the Windows cursor backend, which samples the cursor's handle
// and position and reads a new handle's bitmaps.
func New() (server.Cursor, error) {
	if err := windows.Load(); err != nil {
		return nil, err
	}
	if err := gdi32.Load(); err != nil {
		return nil, err
	}
	return &winCursor{}, nil
}

// NewDisplay returns the cursor over display id, as display.List names it,
// the primary display for "", in its pixels.
func NewDisplay(id string) (server.Cursor, error) {
	c, err := New()
	if err != nil {
		return nil, err
	}
	c.(*winCursor).display = id
	return c, nil
}

// boundsEvery is how often the display's place on the desktop is listed
// again, rather than with each sample.
const boundsEvery = 500 * time.Millisecond

// rect returns the display's place on the desktop: the primary display's
// at the origin, another's as display.List last placed it.
func (c *winCursor) rect() (x, y, w, h int) {
	if c.display != "" {
		if now := c.now(); c.boundsAt.IsZero() || now.Sub(c.boundsAt) >= boundsEvery {
			c.boundsAt, c.bounds = now, [4]int{}
			list, err := display.List()
			if i := display.Find(list, c.display); err == nil && i >= 0 && !list[i].Primary {
				d := list[i]
				c.bounds = [4]int{int(d.Bounds.X), int(d.Bounds.Y), d.Width, d.Height}
			}
		}
		if c.bounds[2] > 0 {
			return c.bounds[0], c.bounds[1], c.bounds[2], c.bounds[3]
		}
	}
	w, h = c.screenSize()
	return 0, 0, w, h
}

// Next returns the cursor's state once its position, visibility or shape
// changes, or when ctx is done.
func (c *winCursor) Next(ctx context.Context) (server.CursorState, error) {
	if err := ctx.Err(); err != nil {
		c.stop()
		return server.CursorState{}, err
	}
	if c.worker == nil {
		c.worker = windows.NewDesktopThread()
		c.worker.Do(func() {
			_, _, _ = c.attachDesktop()
			c.lastDeskCheck = c.now()
		})
	}
	if st, ok := c.sampleOnWorker(); ok {
		return st, nil
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			c.stop()
			return server.CursorState{}, ctx.Err()
		case <-ticker.C:
			if st, ok := c.sampleOnWorker(); ok {
				return st, nil
			}
		}
	}
}

func (c *winCursor) sampleOnWorker() (server.CursorState, bool) {
	var (
		st server.CursorState
		ok bool
	)
	c.worker.Do(func() {
		st, ok = c.sample()
	})
	return st, ok
}

func (c *winCursor) stop() {
	if c.worker != nil {
		c.worker.Stop()
		c.worker = nil
	}
	// The next session gets the shape and position at once.
	c.sent = false
	c.lastDeskCheck = time.Time{}
}

func (c *winCursor) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *winCursor) attachDesktop() (string, bool, error) {
	if c.attachDesktopFn != nil {
		return c.attachDesktopFn()
	}
	// Unit tests mocking cursorInfoFn without attachDesktopFn stay off Win32 desktops.
	if c.cursorInfoFn != nil {
		return "", false, nil
	}
	return windows.AttachInputDesktop()
}

func (c *winCursor) getInfo() (cursorInfo, bool) {
	if c.cursorInfoFn != nil {
		return c.cursorInfoFn()
	}
	info := cursorInfo{size: uint32(unsafe.Sizeof(cursorInfo{}))}
	r, _, _ := getCursorInfo.Call(uintptr(unsafe.Pointer(&info)))
	return info, r != 0
}

func (c *winCursor) screenSize() (int, int) {
	if c.screenSizeFn != nil {
		return c.screenSizeFn()
	}
	return windows.ScreenSize()
}

func (c *winCursor) arrowHandle() uintptr {
	if c.loadArrowFn != nil {
		return c.loadArrowFn()
	}
	r, _, _ := loadCursor.Call(0, idcArrow)
	return r
}

func (c *winCursor) shapeOf(h uintptr) *server.CursorShape {
	if c.readShapeFn != nil {
		return c.readShapeFn(h)
	}
	return readShape(h)
}

func (c *winCursor) sample() (server.CursorState, bool) {
	now := c.now()
	if !c.lastDeskCheck.IsZero() && now.Sub(c.lastDeskCheck) >= desktopCheckInterval {
		c.lastDeskCheck = now
		if _, changed, _ := c.attachDesktop(); changed {
			c.handle = 0
		}
	}
	var x, y int
	visible := false
	handle := c.handle
	info, ok := c.getInfo()
	if !ok {
		// Re-attach to the active input desktop (such as Winlogon) and retry.
		c.lastDeskCheck = now
		if _, changed, err := c.attachDesktop(); err == nil || changed {
			if changed {
				c.handle = 0
				handle = 0
			}
			info, ok = c.getInfo()
		}
	}
	if ok {
		ox, oy, w, h := c.rect()
		x, y = int(info.x)-ox, int(info.y)-oy
		flagVisible := info.flags&(cursorShowing|cursorSuppressed) != 0
		inBounds := x >= 0 && y >= 0 && x < w && y < h
		handle = info.cursor
		if flagVisible && inBounds && handle == 0 {
			handle = c.arrowHandle()
		}
		visible = flagVisible && inBounds && handle != 0
		if w > 0 {
			x = max(0, min(x, w-1))
		}
		if h > 0 {
			y = max(0, min(y, h-1))
		}
	}
	posChanged := !c.sent || x != c.x || y != c.y || visible != c.visible
	shapeChanged := !c.sent || (handle != 0 && handle != c.handle)
	if !shapeChanged && !posChanged {
		return server.CursorState{}, false
	}
	var shape *server.CursorShape
	if shapeChanged {
		if handle != 0 {
			shape = c.shapeOf(handle)
		}
		if shape != nil {
			c.handle = handle
		} else if !c.sent {
			if arrow := c.arrowHandle(); arrow != 0 && arrow != handle {
				if shape = c.shapeOf(arrow); shape != nil {
					c.handle = arrow
				}
			}
		}
	}
	if !posChanged && shape == nil {
		return server.CursorState{}, false
	}
	c.sent = true
	c.x, c.y, c.visible = x, y, visible
	return server.CursorState{Shape: shape, X: x, Y: y, Visible: visible}, true
}

// readShape reads a cursor's bitmaps into straight RGBA.
func readShape(cursor uintptr) *server.CursorShape {
	var ii iconInfo
	if r, _, _ := getIconInfo.Call(cursor, uintptr(unsafe.Pointer(&ii))); r == 0 {
		return nil
	}
	defer deleteObject.Call(ii.mask)
	if ii.color != 0 {
		defer deleteObject.Call(ii.color)
	}
	mask, mw, mh := bitsOf(ii.mask)
	if mask == nil {
		return nil
	}
	var pixels []byte
	w, h := mw, mh
	if ii.color != 0 {
		color, cw, ch := bitsOf(ii.color)
		if color == nil || cw != mw || ch != mh {
			return nil
		}
		pixels = colorToRGBA(color, mask)
	} else {
		// A monochrome cursor's mask is its AND bitmap over its XOR one.
		h = mh / 2
		if w <= 0 || h <= 0 {
			return nil
		}
		pixels = monoToRGBA(mask[:w*h*4], mask[w*h*4:], w, h)
	}
	if w <= 0 || h <= 0 {
		return nil
	}
	return &server.CursorShape{
		Width: w, Height: h,
		HotX: max(0, min(int(ii.hotX), w-1)), HotY: max(0, min(int(ii.hotY), h-1)),
		Pixels: pixels,
	}
}

// bitsOf returns a bitmap's pixels as top-down 32-bit BGRA rows, as GDI
// converts them; a monochrome bitmap's are black or white.
func bitsOf(hbm uintptr) ([]byte, int, int) {
	var bm bitmap
	if r, _, _ := getObject.Call(hbm, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); r == 0 || bm.width <= 0 || bm.height <= 0 {
		return nil, 0, 0
	}
	w, h := int(bm.width), int(bm.height)
	var bi struct {
		header bitmapInfoHeader
		colors [2]uint32
	}
	bi.header = bitmapInfoHeader{
		size:  uint32(unsafe.Sizeof(bi.header)),
		width: bm.width, height: -bm.height, planes: 1, bitCount: 32,
	}
	buf := make([]byte, w*h*4)
	dc, _, _ := getDC.Call(0)
	defer releaseDC.Call(0, dc)
	if r, _, _ := getDIBits.Call(dc, hbm, 0, uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bi)), 0); int(r) != h {
		return nil, 0, 0
	}
	return buf, w, h
}

// colorToRGBA turns a color cursor's BGRA pixels into straight RGBA. Its
// alpha is the pixels' own, or the mask's where the pixels carry none.
func colorToRGBA(color, mask []byte) []byte {
	hasAlpha := false
	for i := 3; i < len(color); i += 4 {
		if color[i] != 0 {
			hasAlpha = true
			break
		}
	}
	out := make([]byte, len(color))
	for i := 0; i < len(color); i += 4 {
		a := color[i+3]
		if !hasAlpha {
			a = 255
			if mask[i] != 0 {
				a = 0
			}
		}
		out[i], out[i+1], out[i+2], out[i+3] = color[i+2], color[i+1], color[i], a
	}
	return out
}

// monoToRGBA turns a monochrome cursor's AND and XOR bitmaps into straight
// RGBA. Pixels that invert the screen (a && x), which a picture cannot,
// become black with a 1px white outline on adjacent transparent pixels so
// I-beam and crosshair cursors remain visible on dark backgrounds.
func monoToRGBA(and, xor []byte, w, h int) []byte {
	if w <= 0 || h <= 0 {
		return nil
	}
	n := w * h * 4
	out := make([]byte, n)
	hasInvert := false
	for i := 0; i < n; i += 4 {
		a, x := and[i] != 0, xor[i] != 0
		switch {
		case a && !x: // the screen shows through
		case !a && x:
			out[i], out[i+1], out[i+2], out[i+3] = 255, 255, 255, 255
		case a && x:
			out[i+3] = 255
			hasInvert = true
		default:
			out[i+3] = 255
		}
	}
	if !hasInvert {
		return out
	}
	for y := range h {
		for x := range w {
			idx := (y*w + x) * 4
			if and[idx] == 0 || xor[idx] == 0 {
				continue
			}
			for dy := -1; dy <= 1; dy++ {
				ny := y + dy
				if ny < 0 || ny >= h {
					continue
				}
				for dx := -1; dx <= 1; dx++ {
					nx := x + dx
					if nx < 0 || nx >= w {
						continue
					}
					ni := (ny*w + nx) * 4
					if out[ni+3] == 0 {
						out[ni], out[ni+1], out[ni+2], out[ni+3] = 255, 255, 255, 255
					}
				}
			}
		}
	}
	return out
}
