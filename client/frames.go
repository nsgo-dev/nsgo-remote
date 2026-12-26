package client

import (
	"image"
	"image/draw"
	"math"
	"sync"
	"sync/atomic"

	"github.com/nsgo-dev/nsgo-media/codec"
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

	// nv12 says View draws NV12 planes on the GPU, so the session decodes
	// into planes, the newest of which stay for the GPU picture to take and
	// upload again after a lost device; planesSeq counts them. nv12Refused
	// says the session's decoder cannot give planes.
	nv12        bool
	nv12Refused bool
	planes      *codec.Frame
	planesSeq   uint64
	// pictureAt is the server's clock at the newest picture's capture, for
	// measuring.
	pictureAt atomic.Int64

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

// pushNV12 holds planes as the newest picture for the GPU picture. Planes
// decoded as View returned to RGBA become its picture instead.
func (fs *frameStore) pushNV12(planes *codec.Frame) {
	fs.mu.Lock()
	if !fs.nv12 {
		fs.mu.Unlock()
		fs.pushPicture(nv12ToRGBA(planes))
		return
	}
	fs.planes = planes
	fs.planesSeq++
	fs.mu.Unlock()
}

// wantsNV12 reports whether the session should decode into NV12 planes.
func (fs *frameStore) wantsNV12() bool {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.nv12 && !fs.nv12Refused
}

// refuseNV12 records a decoder without NV12 planes; View then draws RGBA.
func (fs *frameStore) refuseNV12() {
	fs.mu.Lock()
	fs.nv12Refused = true
	fs.mu.Unlock()
}

// setNV12 switches between NV12 planes for the GPU picture and RGBA
// pictures, converting the newest picture once so it stays on screen, and
// reports whether the session decodes into planes from now on.
func (fs *frameStore) setNV12(on bool) bool {
	fs.mu.Lock()
	if on == fs.nv12 || (on && fs.nv12Refused) {
		defer fs.mu.Unlock()
		return fs.nv12 && !fs.nv12Refused
	}
	fs.nv12 = on
	if on {
		newest := fs.pending
		if newest == nil {
			newest = fs.shown
		}
		if newest != nil && fs.planes == nil {
			fs.planes = rgbaToNV12(newest.img)
			fs.planesSeq++
		}
		fs.mu.Unlock()
		return true
	}
	planes := fs.planes
	fs.planes = nil
	fs.mu.Unlock()
	if planes != nil {
		fs.pushPicture(nv12ToRGBA(planes))
	}
	return false
}

// newest returns a copy of the newest picture, nil before the first.
func (fs *frameStore) newest() *image.RGBA {
	fs.mu.Lock()
	if planes := fs.planes; planes != nil {
		fs.mu.Unlock()
		return nv12ToRGBA(planes)
	}
	defer fs.mu.Unlock()
	buf := fs.pending
	if buf == nil {
		buf = fs.shown
	}
	if buf == nil {
		return nil
	}
	img := image.NewRGBA(buf.img.Rect)
	copy(img.Pix, buf.img.Pix)
	return img
}

// takePlanes returns the newest planes and their sequence number when they
// are newer than seen.
func (fs *frameStore) takePlanes(seen uint64) (*codec.Frame, uint64, bool) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.planes == nil || fs.planesSeq == seen {
		return nil, seen, false
	}
	return fs.planes, fs.planesSeq, true
}

// refusedNV12 reports whether the session's decoder gives no planes.
func (fs *frameStore) refusedNV12() bool {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.nv12Refused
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

// detach takes the frames back when a View unmounts: the retired one to the
// pool, and the shown one to wait for the next View, or newest, unless there
// is a newer one.
func (fs *frameStore) detach() {
	fs.mu.Lock()
	if fs.retired != nil {
		fs.free = append(fs.free, fs.retired)
		fs.retired = nil
	}
	if fs.shown != nil {
		if fs.pending == nil {
			fs.pending = fs.shown
		} else {
			fs.free = append(fs.free, fs.shown)
		}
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

// yuvMatrix holds the rows of the matrix that turns (Y, U, V, 1), samples
// scaled to [0, 1], into R'G'B'.
type yuvMatrix [3][4]float32

// newYUVMatrix returns the matrix of BT.601 or BT.709 samples in limited or
// full range.
func newYUVMatrix(bt601, fullRange bool) yuvMatrix {
	kr, kb := 0.2126, 0.0722
	if bt601 {
		kr, kb = 0.299, 0.114
	}
	kg := 1 - kr - kb
	// Luma and chroma's scale and offset from samples in [0, 1].
	ys, yo, cs, co := 255.0/219, -16.0/219, 255.0/224, -128.0/224
	if fullRange {
		ys, yo, cs, co = 1, 0, 1, -128.0/255
	}
	rv, bu := 2*(1-kr), 2*(1-kb)
	rows := [3][3]float64{{1, 0, rv}, {1, -bu * kb / kg, -rv * kr / kg}, {1, bu, 0}}
	var m yuvMatrix
	for i, r := range rows {
		m[i] = [4]float32{float32(r[0] * ys), float32(r[1] * cs), float32(r[2] * cs), float32(r[0]*yo + (r[1]+r[2])*co)}
	}
	return m
}

// streamMatrix is the matrix of the server's streams, limited-range BT.709
// as NSGo Media's encoders tag them.
var streamMatrix = newYUVMatrix(false, false)

// nv12ToRGBA converts planes to RGBA through streamMatrix, for the picture
// a View falling back from the GPU shows until the next one.
func nv12ToRGBA(f *codec.Frame) *image.RGBA {
	w, h := f.Width, f.Height
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	m := &streamMatrix
	for y := range h {
		row := img.Pix[y*img.Stride:]
		for x := range w {
			uv := f.UV[(y/2)*f.UVStride+x/2*2:]
			s := [4]float32{float32(f.Data[y*f.Stride+x]) / 255, float32(uv[0]) / 255, float32(uv[1]) / 255, 1}
			for c := range 3 {
				v := m[c][0]*s[0] + m[c][1]*s[1] + m[c][2]*s[2] + m[c][3]
				row[x*4+c] = uint8(math.Round(float64(min(max(v, 0), 1) * 255)))
			}
			row[x*4+3] = 255
		}
	}
	return img
}

// rgbaToNV12 converts an opaque picture to limited-range BT.709 planes, for
// the picture a View turning to the GPU shows until the next one.
func rgbaToNV12(img *image.RGBA) *codec.Frame {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	cw, ch := (w+1)/2, (h+1)/2
	f := &codec.Frame{Format: codec.NV12, Width: w, Height: h, Data: make([]byte, w*h), Stride: w, UV: make([]byte, cw*2*ch), UVStride: cw * 2}
	const kr, kb = 0.2126, 0.0722
	luma := func(r, g, b float64) float64 { return kr*r + (1-kr-kb)*g + kb*b }
	at := func(x, y int) (float64, float64, float64) {
		p := img.Pix[y*img.Stride+x*4:]
		return float64(p[0]) / 255, float64(p[1]) / 255, float64(p[2]) / 255
	}
	for y := range h {
		for x := range w {
			f.Data[y*w+x] = uint8(math.Round(16 + 219*luma(at(x, y))))
		}
	}
	for cy := range ch {
		for cx := range cw {
			var r, g, b float64
			n := 0.0
			for y := 2 * cy; y < min(2*cy+2, h); y++ {
				for x := 2 * cx; x < min(2*cx+2, w); x++ {
					pr, pg, pb := at(x, y)
					r, g, b, n = r+pr, g+pg, b+pb, n+1
				}
			}
			r, g, b = r/n, g/n, b/n
			l := luma(r, g, b)
			i := cy*f.UVStride + cx*2
			f.UV[i] = uint8(math.Round(128 + 224*(b-l)/(2*(1-kb))))
			f.UV[i+1] = uint8(math.Round(128 + 224*(r-l)/(2*(1-kr))))
		}
	}
	return f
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
