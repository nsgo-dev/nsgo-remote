package cursor

import (
	"context"
	"syscall"
	"time"
	"unsafe"

	"github.com/oneo-me/nsgo-remote/internal/windows"
	"github.com/oneo-me/nsgo-remote/server"
)

var (
	gdi32 = syscall.NewLazyDLL("gdi32.dll")

	getCursorInfo = windows.User32.NewProc("GetCursorInfo")
	getIconInfo   = windows.User32.NewProc("GetIconInfo")
	getDC         = windows.User32.NewProc("GetDC")
	releaseDC     = windows.User32.NewProc("ReleaseDC")
	getObject     = gdi32.NewProc("GetObjectW")
	getDIBits     = gdi32.NewProc("GetDIBits")
	deleteObject  = gdi32.NewProc("DeleteObject")
)

// pollInterval is how often the cursor is sampled while a session runs,
// about 60 times a second; Windows tells no one else when it moves.
const pollInterval = 16 * time.Millisecond

const cursorShowing = 1 // CURSOR_SHOWING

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
	sent    bool
	handle  uintptr
	x, y    int
	visible bool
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

// Next returns the cursor's state once its position, visibility or shape
// changes, or when ctx is done.
func (c *winCursor) Next(ctx context.Context) (server.CursorState, error) {
	if st, ok := c.sample(); ok {
		return st, nil
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// The next session gets the shape and position at once.
			c.sent = false
			return server.CursorState{}, ctx.Err()
		case <-ticker.C:
			if st, ok := c.sample(); ok {
				return st, nil
			}
		}
	}
}

func (c *winCursor) sample() (server.CursorState, bool) {
	info := cursorInfo{size: uint32(unsafe.Sizeof(cursorInfo{}))}
	var x, y int
	visible := false
	// It fails on the secure desktop, where the cursor is not the session's.
	if r, _, _ := getCursorInfo.Call(uintptr(unsafe.Pointer(&info))); r != 0 {
		w, h := windows.ScreenSize()
		x, y = int(info.x), int(info.y)
		visible = info.flags&cursorShowing != 0 && info.cursor != 0 && x >= 0 && y >= 0 && x < w && y < h
		x, y = max(0, min(x, w-1)), max(0, min(y, h-1))
	} else {
		info.cursor = c.handle
	}
	shapeChanged := !c.sent || info.cursor != c.handle
	if !shapeChanged && x == c.x && y == c.y && visible == c.visible {
		return server.CursorState{}, false
	}
	var shape *server.CursorShape
	if shapeChanged && info.cursor != 0 {
		shape = readShape(info.cursor)
	}
	c.sent, c.handle = true, info.cursor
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
		pixels = monoToRGBA(mask[:w*h*4], mask[w*h*4:])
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
// RGBA. Pixels that invert the screen, which a picture cannot, become
// black.
func monoToRGBA(and, xor []byte) []byte {
	out := make([]byte, len(and))
	for i := 0; i < len(and); i += 4 {
		a, x := and[i] != 0, xor[i] != 0
		switch {
		case a && !x: // the screen shows through
		case !a && x:
			out[i], out[i+1], out[i+2], out[i+3] = 255, 255, 255, 255
		default:
			out[i+3] = 255
		}
	}
	return out
}
