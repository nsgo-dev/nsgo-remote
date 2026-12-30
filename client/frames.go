package client

import (
	"encoding/binary"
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
		fs.pushNV12AsRGBA(planes)
		return
	}
	fs.planes = planes
	fs.planesSeq++
	fs.mu.Unlock()
}

// pushNV12AsRGBA converts NV12 planes directly into a pooled RGBA buffer,
// avoiding an intermediate RGBA allocation and full-frame copy.
func (fs *frameStore) pushNV12AsRGBA(planes *codec.Frame) {
	if planes == nil || planes.Width <= 0 || planes.Height <= 0 {
		return
	}
	buf := fs.acquire(planes.Width, planes.Height)
	nv12ToRGBAInto(buf.img, planes)

	fs.mu.Lock()
	if fs.pending != nil {
		fs.free = append(fs.free, fs.pending)
	}
	fs.pending = buf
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
		fs.pushNV12AsRGBA(planes)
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
var (
	streamMatrix = newYUVMatrix(false, false)

	// 16-bit fixed-point lookup tables derived from streamMatrix for fast
	// CPU NV12-to-RGBA fallback conversion. streamYOffTab pre-bakes
	// streamClampOff<<16 so (yy+chroma)>>16 indexes pre-shifted RGB clamp
	// tables directly without per-channel offset additions or shifts.
	streamYTab     [256]int32
	streamYOffTab  [256]int32
	streamRVTab    [256]int32
	streamGUTab    [256]int32
	streamGVTab    [256]int32
	streamBUTab    [256]int32
	streamClampTab [1024]uint8
	streamClampR   [1024]uint32
	streamClampG   [1024]uint32
	streamClampB   [1024]uint32

	// 16-bit fixed-point lookup tables for RGBA-to-NV12 luma conversion,
	// matching (11966*r + 40255*g + 4064*b + 32768)>>16 + 16 bit-for-bit.
	rgbYRTab [256]int32
	rgbYGTab [256]int32
	rgbYBTab [256]int32
)

const streamClampOff = 384

func init() {
	m := &streamMatrix
	for i := range 256 {
		f := float64(i)
		streamYTab[i] = int32(math.Round(float64(m[0][0])*f*65536)) + 32768
		streamYOffTab[i] = streamYTab[i] + (streamClampOff << 16)
		streamRVTab[i] = int32(math.Round((float64(m[0][2])*f + float64(m[0][3])*255) * 65536))
		streamGUTab[i] = int32(math.Round((float64(m[1][1])*f + float64(m[1][3])*255) * 65536))
		streamGVTab[i] = int32(math.Round(float64(m[1][2]) * f * 65536))
		streamBUTab[i] = int32(math.Round((float64(m[2][1])*f + float64(m[2][3])*255) * 65536))
		rgbYRTab[i] = 11966*int32(i) + 32768 + (16 << 16)
		rgbYGTab[i] = 40255 * int32(i)
		rgbYBTab[i] = 4064 * int32(i)
	}
	for i := range streamClampTab {
		v := i - streamClampOff
		var c uint8
		if v < 0 {
			c = 0
		} else if v > 255 {
			c = 255
		} else {
			c = uint8(v)
		}
		streamClampTab[i] = c
		streamClampR[i] = uint32(c)
		streamClampG[i] = uint32(c) << 8
		streamClampB[i] = (uint32(c) << 16) | 0xFF000000
	}
}

func clampUint8(v int32) uint8 {
	if uint32(v) <= 255 {
		return uint8(v)
	}
	if v < 0 {
		return 0
	}
	return 255
}

// nv12ToRGBA converts planes to RGBA through streamMatrix, for the picture
// a View falling back from the GPU shows until the next one.
func nv12ToRGBA(f *codec.Frame) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, f.Width, f.Height))
	nv12ToRGBAInto(img, f)
	return img
}

// nv12ToRGBAInto converts planes into dst through streamMatrix without
// allocating a new image.
func nv12ToRGBAInto(img *image.RGBA, f *codec.Frame) {
	w, h := f.Width, f.Height
	if w <= 0 || h <= 0 {
		return
	}
	evenW, evenH := w&^1, h&^1
	for y := 0; y < evenH; y += 2 {
		yrow0 := f.Data[y*f.Stride : y*f.Stride+w]
		yrow1 := f.Data[(y+1)*f.Stride : (y+1)*f.Stride+w]
		uvrow := f.UV[(y/2)*f.UVStride:]
		drow0 := img.Pix[y*img.Stride : y*img.Stride+w*4]
		drow1 := img.Pix[(y+1)*img.Stride : (y+1)*img.Stride+w*4]
		y0, y1 := yrow0[:evenW], yrow1[:evenW]
		uv := uvrow[:evenW]
		d0, d1 := drow0[:evenW*4], drow1[:evenW*4]
		for len(y0) >= 4 && len(y1) >= 4 && len(uv) >= 4 && len(d0) >= 16 && len(d1) >= 16 {
			_ = y0[3]
			_ = y1[3]
			_ = uv[3]
			_ = d0[15]
			_ = d1[15]

			u0, v0 := uv[0], uv[1]
			rv0 := streamRVTab[v0]
			guv0 := streamGUTab[u0] + streamGVTab[v0]
			bu0 := streamBUTab[u0]

			yy0 := streamYOffTab[y0[0]]
			p00 := streamClampR[uint((yy0+rv0)>>16)&1023] |
				streamClampG[uint((yy0+guv0)>>16)&1023] |
				streamClampB[uint((yy0+bu0)>>16)&1023]
			yy1 := streamYOffTab[y0[1]]
			p10 := streamClampR[uint((yy1+rv0)>>16)&1023] |
				streamClampG[uint((yy1+guv0)>>16)&1023] |
				streamClampB[uint((yy1+bu0)>>16)&1023]
			binary.LittleEndian.PutUint64(d0[0:], uint64(p00)|uint64(p10)<<32)

			yy2 := streamYOffTab[y1[0]]
			p01 := streamClampR[uint((yy2+rv0)>>16)&1023] |
				streamClampG[uint((yy2+guv0)>>16)&1023] |
				streamClampB[uint((yy2+bu0)>>16)&1023]
			yy3 := streamYOffTab[y1[1]]
			p11 := streamClampR[uint((yy3+rv0)>>16)&1023] |
				streamClampG[uint((yy3+guv0)>>16)&1023] |
				streamClampB[uint((yy3+bu0)>>16)&1023]
			binary.LittleEndian.PutUint64(d1[0:], uint64(p01)|uint64(p11)<<32)

			u1, v1 := uv[2], uv[3]
			rv1 := streamRVTab[v1]
			guv1 := streamGUTab[u1] + streamGVTab[v1]
			bu1 := streamBUTab[u1]

			yy4 := streamYOffTab[y0[2]]
			p20 := streamClampR[uint((yy4+rv1)>>16)&1023] |
				streamClampG[uint((yy4+guv1)>>16)&1023] |
				streamClampB[uint((yy4+bu1)>>16)&1023]
			yy5 := streamYOffTab[y0[3]]
			p30 := streamClampR[uint((yy5+rv1)>>16)&1023] |
				streamClampG[uint((yy5+guv1)>>16)&1023] |
				streamClampB[uint((yy5+bu1)>>16)&1023]
			binary.LittleEndian.PutUint64(d0[8:], uint64(p20)|uint64(p30)<<32)

			yy6 := streamYOffTab[y1[2]]
			p21 := streamClampR[uint((yy6+rv1)>>16)&1023] |
				streamClampG[uint((yy6+guv1)>>16)&1023] |
				streamClampB[uint((yy6+bu1)>>16)&1023]
			yy7 := streamYOffTab[y1[3]]
			p31 := streamClampR[uint((yy7+rv1)>>16)&1023] |
				streamClampG[uint((yy7+guv1)>>16)&1023] |
				streamClampB[uint((yy7+bu1)>>16)&1023]
			binary.LittleEndian.PutUint64(d1[8:], uint64(p21)|uint64(p31)<<32)

			y0 = y0[4:]
			y1 = y1[4:]
			uv = uv[4:]
			d0 = d0[16:]
			d1 = d1[16:]
		}
		for len(y0) >= 2 && len(y1) >= 2 && len(uv) >= 2 && len(d0) >= 8 && len(d1) >= 8 {
			u, v := uv[0], uv[1]
			rv := streamRVTab[v]
			guv := streamGUTab[u] + streamGVTab[v]
			bu := streamBUTab[u]

			yy0 := streamYOffTab[y0[0]]
			p00 := streamClampR[uint((yy0+rv)>>16)&1023] |
				streamClampG[uint((yy0+guv)>>16)&1023] |
				streamClampB[uint((yy0+bu)>>16)&1023]
			yy1 := streamYOffTab[y0[1]]
			p10 := streamClampR[uint((yy1+rv)>>16)&1023] |
				streamClampG[uint((yy1+guv)>>16)&1023] |
				streamClampB[uint((yy1+bu)>>16)&1023]
			binary.LittleEndian.PutUint64(d0, uint64(p00)|uint64(p10)<<32)

			yy2 := streamYOffTab[y1[0]]
			p01 := streamClampR[uint((yy2+rv)>>16)&1023] |
				streamClampG[uint((yy2+guv)>>16)&1023] |
				streamClampB[uint((yy2+bu)>>16)&1023]
			yy3 := streamYOffTab[y1[1]]
			p11 := streamClampR[uint((yy3+rv)>>16)&1023] |
				streamClampG[uint((yy3+guv)>>16)&1023] |
				streamClampB[uint((yy3+bu)>>16)&1023]
			binary.LittleEndian.PutUint64(d1, uint64(p01)|uint64(p11)<<32)

			y0 = y0[2:]
			y1 = y1[2:]
			uv = uv[2:]
			d0 = d0[8:]
			d1 = d1[8:]
		}
		if evenW < w {
			u, v := uvrow[evenW], uvrow[evenW+1]
			rv := streamRVTab[v]
			guv := streamGUTab[u] + streamGVTab[v]
			bu := streamBUTab[u]
			o := evenW * 4

			yy := streamYOffTab[yrow0[evenW]]
			binary.LittleEndian.PutUint32(drow0[o:],
				streamClampR[uint((yy+rv)>>16)&1023]|
					streamClampG[uint((yy+guv)>>16)&1023]|
					streamClampB[uint((yy+bu)>>16)&1023])

			yy = streamYOffTab[yrow1[evenW]]
			binary.LittleEndian.PutUint32(drow1[o:],
				streamClampR[uint((yy+rv)>>16)&1023]|
					streamClampG[uint((yy+guv)>>16)&1023]|
					streamClampB[uint((yy+bu)>>16)&1023])
		}
	}
	if evenH < h {
		yrow := f.Data[evenH*f.Stride : evenH*f.Stride+w]
		uvrow := f.UV[(evenH/2)*f.UVStride:]
		drow := img.Pix[evenH*img.Stride : evenH*img.Stride+w*4]
		_ = drow[w*4-1]
		for x := 0; x < w; x++ {
			uv := x &^ 1
			u, v := uvrow[uv], uvrow[uv+1]
			yy := streamYOffTab[yrow[x]]
			binary.LittleEndian.PutUint32(drow[x*4:],
				streamClampR[uint((yy+streamRVTab[v])>>16)&1023]|
					streamClampG[uint((yy+streamGUTab[u]+streamGVTab[v])>>16)&1023]|
					streamClampB[uint((yy+streamBUTab[u])>>16)&1023])
		}
	}
}

// rgbaToNV12 converts an opaque picture to limited-range BT.709 planes, for
// the picture a View turning to the GPU shows until the next one.
func rgbaToNV12(img *image.RGBA) *codec.Frame {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	cw, ch := (w+1)/2, (h+1)/2
	ySize := w * h
	uvSize := cw * 2 * ch
	buf := make([]byte, ySize+uvSize)
	f := &codec.Frame{Format: codec.NV12, Width: w, Height: h, Data: buf[:ySize:ySize], Stride: w, UV: buf[ySize:], UVStride: cw * 2}
	if w <= 0 || h <= 0 {
		return f
	}
	const uvOff = 32768 + (128 << 16)
	evenW, evenH := w&^1, h&^1
	for y := 0; y < evenH; y += 2 {
		srow0 := img.Pix[y*img.Stride : y*img.Stride+w*4]
		srow1 := img.Pix[(y+1)*img.Stride : (y+1)*img.Stride+w*4]
		yrow0 := f.Data[y*w : (y+1)*w]
		yrow1 := f.Data[(y+1)*w : (y+2)*w]
		uvrow := f.UV[(y/2)*f.UVStride : (y/2)*f.UVStride+cw*2]
		_ = srow0[w*4-1]
		_ = srow1[w*4-1]
		_ = yrow0[w-1]
		_ = yrow1[w-1]
		_ = uvrow[cw*2-1]
		s0, s1 := srow0[:evenW*4], srow1[:evenW*4]
		y0, y1, uv := yrow0[:evenW], yrow1[:evenW], uvrow[:evenW]
		for len(y0) >= 8 && len(y1) >= 8 && len(uv) >= 8 && len(s0) >= 32 && len(s1) >= 32 {
			_ = s0[31]
			_ = s1[31]
			_ = y0[7]
			_ = y1[7]
			_ = uv[7]
			a01 := binary.LittleEndian.Uint64(s0[0:])
			a23 := binary.LittleEndian.Uint64(s0[8:])
			a45 := binary.LittleEndian.Uint64(s0[16:])
			a67 := binary.LittleEndian.Uint64(s0[24:])
			s0 = s0[32:]

			b01 := binary.LittleEndian.Uint64(s1[0:])
			b23 := binary.LittleEndian.Uint64(s1[8:])
			b45 := binary.LittleEndian.Uint64(s1[16:])
			b67 := binary.LittleEndian.Uint64(s1[24:])
			s1 = s1[32:]

			r00, g00, b00 := byte(a01), byte(a01>>8), byte(a01>>16)
			r10, g10, b10 := byte(a01>>32), byte(a01>>40), byte(a01>>48)
			r20, g20, b20 := byte(a23), byte(a23>>8), byte(a23>>16)
			r30, g30, b30 := byte(a23>>32), byte(a23>>40), byte(a23>>48)
			r40, g40, b40 := byte(a45), byte(a45>>8), byte(a45>>16)
			r50, g50, b50 := byte(a45>>32), byte(a45>>40), byte(a45>>48)
			r60, g60, b60 := byte(a67), byte(a67>>8), byte(a67>>16)
			r70, g70, b70 := byte(a67>>32), byte(a67>>40), byte(a67>>48)

			r01, g01, b01c := byte(b01), byte(b01>>8), byte(b01>>16)
			r11, g11, b11 := byte(b01>>32), byte(b01>>40), byte(b01>>48)
			r21, g21, b21 := byte(b23), byte(b23>>8), byte(b23>>16)
			r31, g31, b31 := byte(b23>>32), byte(b23>>40), byte(b23>>48)
			r41, g41, b41 := byte(b45), byte(b45>>8), byte(b45>>16)
			r51, g51, b51 := byte(b45>>32), byte(b45>>40), byte(b45>>48)
			r61, g61, b61 := byte(b67), byte(b67>>8), byte(b67>>16)
			r71, g71, b71 := byte(b67>>32), byte(b67>>40), byte(b67>>48)

			y00 := uint64(byte((rgbYRTab[r00] + rgbYGTab[g00] + rgbYBTab[b00]) >> 16))
			y10 := uint64(byte((rgbYRTab[r10] + rgbYGTab[g10] + rgbYBTab[b10]) >> 16))
			y20 := uint64(byte((rgbYRTab[r20] + rgbYGTab[g20] + rgbYBTab[b20]) >> 16))
			y30 := uint64(byte((rgbYRTab[r30] + rgbYGTab[g30] + rgbYBTab[b30]) >> 16))
			y40 := uint64(byte((rgbYRTab[r40] + rgbYGTab[g40] + rgbYBTab[b40]) >> 16))
			y50 := uint64(byte((rgbYRTab[r50] + rgbYGTab[g50] + rgbYBTab[b50]) >> 16))
			y60 := uint64(byte((rgbYRTab[r60] + rgbYGTab[g60] + rgbYBTab[b60]) >> 16))
			y70 := uint64(byte((rgbYRTab[r70] + rgbYGTab[g70] + rgbYBTab[b70]) >> 16))
			binary.LittleEndian.PutUint64(y0, y00|y10<<8|y20<<16|y30<<24|y40<<32|y50<<40|y60<<48|y70<<56)
			y0 = y0[8:]

			y01v := uint64(byte((rgbYRTab[r01] + rgbYGTab[g01] + rgbYBTab[b01c]) >> 16))
			y11 := uint64(byte((rgbYRTab[r11] + rgbYGTab[g11] + rgbYBTab[b11]) >> 16))
			y21 := uint64(byte((rgbYRTab[r21] + rgbYGTab[g21] + rgbYBTab[b21]) >> 16))
			y31 := uint64(byte((rgbYRTab[r31] + rgbYGTab[g31] + rgbYBTab[b31]) >> 16))
			y41 := uint64(byte((rgbYRTab[r41] + rgbYGTab[g41] + rgbYBTab[b41]) >> 16))
			y51 := uint64(byte((rgbYRTab[r51] + rgbYGTab[g51] + rgbYBTab[b51]) >> 16))
			y61 := uint64(byte((rgbYRTab[r61] + rgbYGTab[g61] + rgbYBTab[b61]) >> 16))
			y71 := uint64(byte((rgbYRTab[r71] + rgbYGTab[g71] + rgbYBTab[b71]) >> 16))
			binary.LittleEndian.PutUint64(y1, y01v|y11<<8|y21<<16|y31<<24|y41<<32|y51<<40|y61<<48|y71<<56)
			y1 = y1[8:]

			sr0 := int32(r00) + int32(r10) + int32(r01) + int32(r11)
			sg0 := int32(g00) + int32(g10) + int32(g01) + int32(g11)
			sb0 := int32(b00) + int32(b10) + int32(b01c) + int32(b11)
			u0 := uint64(byte((-1649*sr0 - 5546*sg0 + 7195*sb0 + uvOff) >> 16))
			v0 := uint64(byte((7195*sr0 - 6535*sg0 - 660*sb0 + uvOff) >> 16))

			sr1 := int32(r20) + int32(r30) + int32(r21) + int32(r31)
			sg1 := int32(g20) + int32(g30) + int32(g21) + int32(g31)
			sb1 := int32(b20) + int32(b30) + int32(b21) + int32(b31)
			u1 := uint64(byte((-1649*sr1 - 5546*sg1 + 7195*sb1 + uvOff) >> 16))
			v1 := uint64(byte((7195*sr1 - 6535*sg1 - 660*sb1 + uvOff) >> 16))

			sr2 := int32(r40) + int32(r50) + int32(r41) + int32(r51)
			sg2 := int32(g40) + int32(g50) + int32(g41) + int32(g51)
			sb2 := int32(b40) + int32(b50) + int32(b41) + int32(b51)
			u2 := uint64(byte((-1649*sr2 - 5546*sg2 + 7195*sb2 + uvOff) >> 16))
			v2 := uint64(byte((7195*sr2 - 6535*sg2 - 660*sb2 + uvOff) >> 16))

			sr3 := int32(r60) + int32(r70) + int32(r61) + int32(r71)
			sg3 := int32(g60) + int32(g70) + int32(g61) + int32(g71)
			sb3 := int32(b60) + int32(b70) + int32(b61) + int32(b71)
			u3 := uint64(byte((-1649*sr3 - 5546*sg3 + 7195*sb3 + uvOff) >> 16))
			v3 := uint64(byte((7195*sr3 - 6535*sg3 - 660*sb3 + uvOff) >> 16))
			binary.LittleEndian.PutUint64(uv, u0|v0<<8|u1<<16|v1<<24|u2<<32|v2<<40|u3<<48|v3<<56)
			uv = uv[8:]
		}
		for len(y0) >= 2 && len(y1) >= 2 && len(uv) >= 2 && len(s0) >= 8 && len(s1) >= 8 {
			r00, g00, b00 := s0[0], s0[1], s0[2]
			r10, g10, b10 := s0[4], s0[5], s0[6]
			s0 = s0[8:]
			r01, g01, b01 := s1[0], s1[1], s1[2]
			r11, g11, b11 := s1[4], s1[5], s1[6]
			s1 = s1[8:]

			y0[0] = byte((rgbYRTab[r00] + rgbYGTab[g00] + rgbYBTab[b00]) >> 16)
			y0[1] = byte((rgbYRTab[r10] + rgbYGTab[g10] + rgbYBTab[b10]) >> 16)
			y0 = y0[2:]
			y1[0] = byte((rgbYRTab[r01] + rgbYGTab[g01] + rgbYBTab[b01]) >> 16)
			y1[1] = byte((rgbYRTab[r11] + rgbYGTab[g11] + rgbYBTab[b11]) >> 16)
			y1 = y1[2:]

			sr := int32(r00) + int32(r10) + int32(r01) + int32(r11)
			sg := int32(g00) + int32(g10) + int32(g01) + int32(g11)
			sb := int32(b00) + int32(b10) + int32(b01) + int32(b11)
			uv[0] = byte((-1649*sr - 5546*sg + 7195*sb + uvOff) >> 16)
			uv[1] = byte((7195*sr - 6535*sg - 660*sb + uvOff) >> 16)
			uv = uv[2:]
		}
		if evenW < w {
			o := evenW * 4
			r00, g00, b00 := srow0[o], srow0[o+1], srow0[o+2]
			r01, g01, b01 := srow1[o], srow1[o+1], srow1[o+2]
			yrow0[evenW] = byte((rgbYRTab[r00] + rgbYGTab[g00] + rgbYBTab[b00]) >> 16)
			yrow1[evenW] = byte((rgbYRTab[r01] + rgbYGTab[g01] + rgbYBTab[b01]) >> 16)
			sr := (int32(r00) + int32(r01)) << 1
			sg := (int32(g00) + int32(g01)) << 1
			sb := (int32(b00) + int32(b01)) << 1
			uvrow[evenW] = byte((-1649*sr - 5546*sg + 7195*sb + uvOff) >> 16)
			uvrow[evenW+1] = byte((7195*sr - 6535*sg - 660*sb + uvOff) >> 16)
		}
	}
	if evenH < h {
		srow := img.Pix[evenH*img.Stride : evenH*img.Stride+w*4]
		yrow := f.Data[evenH*w : (evenH+1)*w]
		uvrow := f.UV[(evenH/2)*f.UVStride : (evenH/2)*f.UVStride+cw*2]
		for x := 0; x < evenW; x += 2 {
			o := x * 4
			r0, g0, b0 := srow[o], srow[o+1], srow[o+2]
			r1, g1, b1 := srow[o+4], srow[o+5], srow[o+6]
			yrow[x] = byte((rgbYRTab[r0] + rgbYGTab[g0] + rgbYBTab[b0]) >> 16)
			yrow[x+1] = byte((rgbYRTab[r1] + rgbYGTab[g1] + rgbYBTab[b1]) >> 16)
			sr := (int32(r0) + int32(r1)) << 1
			sg := (int32(g0) + int32(g1)) << 1
			sb := (int32(b0) + int32(b1)) << 1
			uvrow[x] = byte((-1649*sr - 5546*sg + 7195*sb + uvOff) >> 16)
			uvrow[x+1] = byte((7195*sr - 6535*sg - 660*sb + uvOff) >> 16)
		}
		if evenW < w {
			o := evenW * 4
			r0, g0, b0 := srow[o], srow[o+1], srow[o+2]
			yrow[evenW] = byte((rgbYRTab[r0] + rgbYGTab[g0] + rgbYBTab[b0]) >> 16)
			sr, sg, sb := int32(r0)<<2, int32(g0)<<2, int32(b0)<<2
			uvrow[evenW] = byte((-1649*sr - 5546*sg + 7195*sb + uvOff) >> 16)
			uvrow[evenW+1] = byte((7195*sr - 6535*sg - 660*sb + uvOff) >> 16)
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
	_ = src[n-1]
	_ = dst[n-1]
	i := 0
	for ; i+8 <= n; i += 8 {
		v := binary.LittleEndian.Uint64(src[i:])
		am := v & 0xFF000000FF000000
		if am == 0 {
			continue
		}
		if am == 0xFF000000FF000000 {
			binary.LittleEndian.PutUint64(dst[i:], v)
			continue
		}
		p0 := uint32(v)
		if a0 := p0 >> 24; a0 == 255 {
			binary.LittleEndian.PutUint32(dst[i:], p0)
		} else if a0 != 0 {
			r := (((p0&0xFF)*a0 + 128) * 257) >> 16
			g := ((((p0>>8)&0xFF)*a0 + 128) * 257) >> 16
			b := ((((p0>>16)&0xFF)*a0 + 128) * 257) >> 16
			binary.LittleEndian.PutUint32(dst[i:], r|g<<8|b<<16|a0<<24)
		}
		p1 := uint32(v >> 32)
		if a1 := p1 >> 24; a1 == 255 {
			binary.LittleEndian.PutUint32(dst[i+4:], p1)
		} else if a1 != 0 {
			r := (((p1&0xFF)*a1 + 128) * 257) >> 16
			g := ((((p1>>8)&0xFF)*a1 + 128) * 257) >> 16
			b := ((((p1>>16)&0xFF)*a1 + 128) * 257) >> 16
			binary.LittleEndian.PutUint32(dst[i+4:], r|g<<8|b<<16|a1<<24)
		}
	}
	for ; i < n; i += 4 {
		a := uint32(src[i+3])
		switch a {
		case 0:
			// dst is already zero-initialized.
		case 255:
			binary.LittleEndian.PutUint32(dst[i:], binary.LittleEndian.Uint32(src[i:]))
		default:
			r := ((uint32(src[i])*a + 128) * 257) >> 16
			g := ((uint32(src[i+1])*a + 128) * 257) >> 16
			b := ((uint32(src[i+2])*a + 128) * 257) >> 16
			binary.LittleEndian.PutUint32(dst[i:], r|g<<8|b<<16|a<<24)
		}
	}
	return img
}
