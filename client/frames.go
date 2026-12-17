package client

import (
	"image"
	"image/draw"
	"sync"
)

// framePoolLimit bounds the RGBA buffers a session keeps for View: one
// shown, one retiring until the next commit finishes copying it, and one
// holding the newest decoded picture waiting for the next display frame.
const framePoolLimit = 3

// frameBuf is one pooled RGBA buffer owned by a session's frameStore.
type frameBuf struct {
	img *image.RGBA
}

// frameStore holds the newest picture and cursor state for client.View
// without ever blocking Session's receive goroutine.
type frameStore struct {
	mu sync.Mutex

	free    []*frameBuf
	pending *frameBuf
	shown   *frameBuf
	retired *frameBuf
	total   int

	cursorShape   CursorShape
	cursorImg     *image.RGBA
	cursorShapeV  uint64
	cursorX       int
	cursorY       int
	cursorVisible bool
	cursorHasPos  bool
	cursorSeq     uint64
}

// pushPicture copies img into a pooled RGBA buffer and replaces any
// unpresented pending frame, so receive never blocks and memory stays
// bounded.
func (fs *frameStore) pushPicture(img image.Image) {
	if img == nil {
		return
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	buf := fs.acquire(w, h)
	copyToRGBA(buf.img, img)

	fs.mu.Lock()
	if fs.pending != nil {
		fs.free = append(fs.free, fs.pending)
	}
	fs.pending = buf
	fs.mu.Unlock()
}

// acquire returns a buffer of size w×h from the pool, reusing any
// unpresented pending buffer first so it never blocks.
func (fs *frameStore) acquire(w, h int) *frameBuf {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	if fs.pending != nil {
		fs.free = append(fs.free, fs.pending)
		fs.pending = nil
	}
	for i, b := range fs.free {
		if b.img.Rect.Dx() == w && b.img.Rect.Dy() == h {
			fs.free = append(fs.free[:i], fs.free[i+1:]...)
			return b
		}
	}
	if len(fs.free) > 0 {
		// Drop a free buffer of a different size so total stays bounded.
		fs.free = fs.free[1:]
		fs.total--
	}
	if fs.total < framePoolLimit {
		fs.total++
	}
	return &frameBuf{img: image.NewRGBA(image.Rect(0, 0, w, h))}
}

// present runs on the UI engine goroutine at each display frame. It returns
// the frame retired on the previous display frame (whose commit has now
// finished) back to the pool, and promotes any newer pending frame to shown.
func (fs *frameStore) present() (img *image.RGBA, changed bool) {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	if fs.retired != nil {
		fs.free = append(fs.free, fs.retired)
		fs.retired = nil
	}
	if fs.pending != nil {
		if fs.shown != nil {
			fs.retired = fs.shown
		}
		fs.shown = fs.pending
		fs.pending = nil
		return fs.shown.img, true
	}
	if fs.shown != nil {
		return fs.shown.img, false
	}
	return nil, false
}

// detach returns the shown and retired frames to the pool when a View
// unmounts.
func (fs *frameStore) detach() {
	fs.mu.Lock()
	if fs.retired != nil {
		fs.free = append(fs.free, fs.retired)
		fs.retired = nil
	}
	if fs.shown != nil {
		fs.free = append(fs.free, fs.shown)
		fs.shown = nil
	}
	fs.mu.Unlock()
}

// pushCursorShape stores the latest cursor shape and premultiplies its
// straight RGBA pixels into an *image.RGBA for core.Image.
func (fs *frameStore) pushCursorShape(s CursorShape) {
	img := premultiplyCursor(s)
	fs.mu.Lock()
	fs.cursorShape = CursorShape{
		Width: s.Width, Height: s.Height,
		HotX: s.HotX, HotY: s.HotY,
	}
	fs.cursorImg = img
	fs.cursorShapeV++
	fs.cursorSeq++
	fs.mu.Unlock()
}

// pushCursorPosition stores the latest cursor hot spot in picture pixels.
func (fs *frameStore) pushCursorPosition(x, y int, visible bool) {
	fs.mu.Lock()
	fs.cursorX = x
	fs.cursorY = y
	fs.cursorVisible = visible
	fs.cursorHasPos = true
	fs.cursorSeq++
	fs.mu.Unlock()
}

type cursorSnapshot struct {
	img     *image.RGBA
	version uint64
	width   int
	height  int
	hotX    int
	hotY    int
	x, y    int
	visible bool
	// hidden says the server reported its cursor hidden, as a game does
	// while it turns the camera.
	hidden bool
	seq    uint64
}

func (fs *frameStore) cursor() cursorSnapshot {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return cursorSnapshot{
		img:     fs.cursorImg,
		version: fs.cursorShapeV,
		width:   fs.cursorShape.Width,
		height:  fs.cursorShape.Height,
		hotX:    fs.cursorShape.HotX,
		hotY:    fs.cursorShape.HotY,
		x:       fs.cursorX,
		y:       fs.cursorY,
		visible: fs.cursorVisible && fs.cursorHasPos && fs.cursorImg != nil,
		hidden:  fs.cursorHasPos && !fs.cursorVisible,
		seq:     fs.cursorSeq,
	}
}

func copyToRGBA(dst *image.RGBA, src image.Image) {
	if rgba, ok := src.(*image.RGBA); ok && rgba.Rect.Min == (image.Point{}) && rgba.Stride == dst.Stride && len(rgba.Pix) == len(dst.Pix) {
		copy(dst.Pix, rgba.Pix)
		return
	}
	draw.Draw(dst, dst.Rect, src, src.Bounds().Min, draw.Src)
}

// premultiplyCursor turns straight RGBA cursor rows into a premultiplied
// *image.RGBA suitable for core.Image.
func premultiplyCursor(s CursorShape) *image.RGBA {
	if s.Width <= 0 || s.Height <= 0 || len(s.Pixels) < s.Width*s.Height*4 {
		return nil
	}
	img := image.NewRGBA(image.Rect(0, 0, s.Width, s.Height))
	n := s.Width * s.Height * 4
	src := s.Pixels[:n]
	dst := img.Pix[:n]
	for i := 0; i < n; i += 4 {
		a := uint16(src[i+3])
		switch a {
		case 0:
			dst[i], dst[i+1], dst[i+2], dst[i+3] = 0, 0, 0, 0
		case 255:
			dst[i], dst[i+1], dst[i+2], dst[i+3] = src[i], src[i+1], src[i+2], 255
		default:
			dst[i] = byte((uint16(src[i])*a + 127) / 255)
			dst[i+1] = byte((uint16(src[i+1])*a + 127) / 255)
			dst[i+2] = byte((uint16(src[i+2])*a + 127) / 255)
			dst[i+3] = byte(a)
		}
	}
	return img
}
