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
	// CPU NV12-to-RGBA fallback conversion.
	streamYTab     [256]int32
	streamRVTab    [256]int32
	streamGUTab    [256]int32
	streamGVTab    [256]int32
	streamBUTab    [256]int32
	streamClampTab [1024]uint8
)

const streamClampOff = 384

func init() {
	m := &streamMatrix
	for i := range 256 {
		f := float64(i)
		streamYTab[i] = int32(math.Round(float64(m[0][0])*f*65536)) + 32768
		streamRVTab[i] = int32(math.Round((float64(m[0][2])*f + float64(m[0][3])*255) * 65536))
		streamGUTab[i] = int32(math.Round((float64(m[1][1])*f + float64(m[1][3])*255) * 65536))
		streamGVTab[i] = int32(math.Round(float64(m[1][2]) * f * 65536))
		streamBUTab[i] = int32(math.Round((float64(m[2][1])*f + float64(m[2][3])*255) * 65536))
	}
	for i := range streamClampTab {
		v := i - streamClampOff
		if v < 0 {
			streamClampTab[i] = 0
		} else if v > 255 {
			streamClampTab[i] = 255
		} else {
			streamClampTab[i] = uint8(v)
		}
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
		_ = drow0[w*4-1]
		_ = drow1[w*4-1]
		if evenW > 0 {
			_ = yrow0[evenW-1]
			_ = yrow1[evenW-1]
			_ = uvrow[evenW-1]
		}
		for x := 0; x < evenW; x += 2 {
			u, v := uvrow[x], uvrow[x+1]
			rv := streamRVTab[v]
			guv := streamGUTab[u] + streamGVTab[v]
			bu := streamBUTab[u]
			o := x * 4

			yy0 := streamYTab[yrow0[x]]
			p00 := uint32(streamClampTab[uint(((yy0+rv)>>16)+streamClampOff)&1023]) |
				uint32(streamClampTab[uint(((yy0+guv)>>16)+streamClampOff)&1023])<<8 |
				uint32(streamClampTab[uint(((yy0+bu)>>16)+streamClampOff)&1023])<<16 | 0xFF000000

			yy1 := streamYTab[yrow0[x+1]]
			p10 := uint32(streamClampTab[uint(((yy1+rv)>>16)+streamClampOff)&1023]) |
				uint32(streamClampTab[uint(((yy1+guv)>>16)+streamClampOff)&1023])<<8 |
				uint32(streamClampTab[uint(((yy1+bu)>>16)+streamClampOff)&1023])<<16 | 0xFF000000
			binary.LittleEndian.PutUint64(drow0[o:], uint64(p00)|uint64(p10)<<32)

			yy2 := streamYTab[yrow1[x]]
			p01 := uint32(streamClampTab[uint(((yy2+rv)>>16)+streamClampOff)&1023]) |
				uint32(streamClampTab[uint(((yy2+guv)>>16)+streamClampOff)&1023])<<8 |
				uint32(streamClampTab[uint(((yy2+bu)>>16)+streamClampOff)&1023])<<16 | 0xFF000000

			yy3 := streamYTab[yrow1[x+1]]
			p11 := uint32(streamClampTab[uint(((yy3+rv)>>16)+streamClampOff)&1023]) |
				uint32(streamClampTab[uint(((yy3+guv)>>16)+streamClampOff)&1023])<<8 |
				uint32(streamClampTab[uint(((yy3+bu)>>16)+streamClampOff)&1023])<<16 | 0xFF000000
			binary.LittleEndian.PutUint64(drow1[o:], uint64(p01)|uint64(p11)<<32)
		}
		if evenW < w {
			u, v := uvrow[evenW], uvrow[evenW+1]
			rv := streamRVTab[v]
			guv := streamGUTab[u] + streamGVTab[v]
			bu := streamBUTab[u]
			o := evenW * 4

			yy := streamYTab[yrow0[evenW]]
			binary.LittleEndian.PutUint32(drow0[o:],
				uint32(streamClampTab[uint(((yy+rv)>>16)+streamClampOff)&1023])|
					uint32(streamClampTab[uint(((yy+guv)>>16)+streamClampOff)&1023])<<8|
					uint32(streamClampTab[uint(((yy+bu)>>16)+streamClampOff)&1023])<<16|0xFF000000)

			yy = streamYTab[yrow1[evenW]]
			binary.LittleEndian.PutUint32(drow1[o:],
				uint32(streamClampTab[uint(((yy+rv)>>16)+streamClampOff)&1023])|
					uint32(streamClampTab[uint(((yy+guv)>>16)+streamClampOff)&1023])<<8|
					uint32(streamClampTab[uint(((yy+bu)>>16)+streamClampOff)&1023])<<16|0xFF000000)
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
			yy := streamYTab[yrow[x]]
			binary.LittleEndian.PutUint32(drow[x*4:],
				uint32(streamClampTab[uint(((yy+streamRVTab[v])>>16)+streamClampOff)&1023])|
					uint32(streamClampTab[uint(((yy+streamGUTab[u]+streamGVTab[v])>>16)+streamClampOff)&1023])<<8|
					uint32(streamClampTab[uint(((yy+streamBUTab[u])>>16)+streamClampOff)&1023])<<16|0xFF000000)
		}
	}
}

// rgbaToNV12 converts an opaque picture to limited-range BT.709 planes, for
// the picture a View turning to the GPU shows until the next one.
func rgbaToNV12(img *image.RGBA) *codec.Frame {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	cw, ch := (w+1)/2, (h+1)/2
	f := &codec.Frame{Format: codec.NV12, Width: w, Height: h, Data: make([]byte, w*h), Stride: w, UV: make([]byte, cw*2*ch), UVStride: cw * 2}
	if w <= 0 || h <= 0 {
		return f
	}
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
		x := 0
		for ; x+4 <= evenW; x += 4 {
			o := x * 4
			q0a := binary.LittleEndian.Uint64(srow0[o:])
			q0b := binary.LittleEndian.Uint64(srow0[o+8:])
			q1a := binary.LittleEndian.Uint64(srow1[o:])
			q1b := binary.LittleEndian.Uint64(srow1[o+8:])

			r00, g00, b00 := int32(q0a&0xFF), int32((q0a>>8)&0xFF), int32((q0a>>16)&0xFF)
			r10, g10, b10 := int32((q0a>>32)&0xFF), int32((q0a>>40)&0xFF), int32((q0a>>48)&0xFF)
			r20, g20, b20 := int32(q0b&0xFF), int32((q0b>>8)&0xFF), int32((q0b>>16)&0xFF)
			r30, g30, b30 := int32((q0b>>32)&0xFF), int32((q0b>>40)&0xFF), int32((q0b>>48)&0xFF)

			r01, g01, b01 := int32(q1a&0xFF), int32((q1a>>8)&0xFF), int32((q1a>>16)&0xFF)
			r11, g11, b11 := int32((q1a>>32)&0xFF), int32((q1a>>40)&0xFF), int32((q1a>>48)&0xFF)
			r21, g21, b21 := int32(q1b&0xFF), int32((q1b>>8)&0xFF), int32((q1b>>16)&0xFF)
			r31, g31, b31 := int32((q1b>>32)&0xFF), int32((q1b>>40)&0xFF), int32((q1b>>48)&0xFF)

			y00 := uint32(byte((11966*r00+40255*g00+4064*b00+32768)>>16 + 16))
			y10 := uint32(byte((11966*r10+40255*g10+4064*b10+32768)>>16 + 16))
			y20 := uint32(byte((11966*r20+40255*g20+4064*b20+32768)>>16 + 16))
			y30 := uint32(byte((11966*r30+40255*g30+4064*b30+32768)>>16 + 16))
			binary.LittleEndian.PutUint32(yrow0[x:], y00|y10<<8|y20<<16|y30<<24)

			y01 := uint32(byte((11966*r01+40255*g01+4064*b01+32768)>>16 + 16))
			y11 := uint32(byte((11966*r11+40255*g11+4064*b11+32768)>>16 + 16))
			y21 := uint32(byte((11966*r21+40255*g21+4064*b21+32768)>>16 + 16))
			y31 := uint32(byte((11966*r31+40255*g31+4064*b31+32768)>>16 + 16))
			binary.LittleEndian.PutUint32(yrow1[x:], y01|y11<<8|y21<<16|y31<<24)

			sr0 := r00 + r10 + r01 + r11
			sg0 := g00 + g10 + g01 + g11
			sb0 := b00 + b10 + b01 + b11
			u0 := uint32(byte((-1649*sr0-5546*sg0+7195*sb0+32768)>>16 + 128))
			v0 := uint32(byte((7195*sr0-6535*sg0-660*sb0+32768)>>16 + 128))

			sr1 := r20 + r30 + r21 + r31
			sg1 := g20 + g30 + g21 + g31
			sb1 := b20 + b30 + b21 + b31
			u1 := uint32(byte((-1649*sr1-5546*sg1+7195*sb1+32768)>>16 + 128))
			v1 := uint32(byte((7195*sr1-6535*sg1-660*sb1+32768)>>16 + 128))
			binary.LittleEndian.PutUint32(uvrow[x:], u0|v0<<8|u1<<16|v1<<24)
		}
		for ; x < evenW; x += 2 {
			o := x * 4
			q0 := binary.LittleEndian.Uint64(srow0[o:])
			q1 := binary.LittleEndian.Uint64(srow1[o:])
			r00, g00, b00 := int32(q0&0xFF), int32((q0>>8)&0xFF), int32((q0>>16)&0xFF)
			r10, g10, b10 := int32((q0>>32)&0xFF), int32((q0>>40)&0xFF), int32((q0>>48)&0xFF)
			r01, g01, b01 := int32(q1&0xFF), int32((q1>>8)&0xFF), int32((q1>>16)&0xFF)
			r11, g11, b11 := int32((q1>>32)&0xFF), int32((q1>>40)&0xFF), int32((q1>>48)&0xFF)

			yrow0[x] = byte((11966*r00+40255*g00+4064*b00+32768)>>16 + 16)
			yrow0[x+1] = byte((11966*r10+40255*g10+4064*b10+32768)>>16 + 16)
			yrow1[x] = byte((11966*r01+40255*g01+4064*b01+32768)>>16 + 16)
			yrow1[x+1] = byte((11966*r11+40255*g11+4064*b11+32768)>>16 + 16)

			sr := r00 + r10 + r01 + r11
			sg := g00 + g10 + g01 + g11
			sb := b00 + b10 + b01 + b11
			uvrow[x] = byte((-1649*sr-5546*sg+7195*sb+32768)>>16 + 128)
			uvrow[x+1] = byte((7195*sr-6535*sg-660*sb+32768)>>16 + 128)
		}
		if evenW < w {
			o := evenW * 4
			p00 := binary.LittleEndian.Uint32(srow0[o:])
			p01 := binary.LittleEndian.Uint32(srow1[o:])
			r00, g00, b00 := int32(p00&0xFF), int32((p00>>8)&0xFF), int32((p00>>16)&0xFF)
			r01, g01, b01 := int32(p01&0xFF), int32((p01>>8)&0xFF), int32((p01>>16)&0xFF)
			yrow0[evenW] = byte((11966*r00+40255*g00+4064*b00+32768)>>16 + 16)
			yrow1[evenW] = byte((11966*r01+40255*g01+4064*b01+32768)>>16 + 16)
			sr := (r00 + r01) << 1
			sg := (g00 + g01) << 1
			sb := (b00 + b01) << 1
			uvrow[evenW] = byte((-1649*sr-5546*sg+7195*sb+32768)>>16 + 128)
			uvrow[evenW+1] = byte((7195*sr-6535*sg-660*sb+32768)>>16 + 128)
		}
	}
	if evenH < h {
		srow := img.Pix[evenH*img.Stride : evenH*img.Stride+w*4]
		yrow := f.Data[evenH*w : (evenH+1)*w]
		uvrow := f.UV[(evenH/2)*f.UVStride : (evenH/2)*f.UVStride+cw*2]
		for x := 0; x < evenW; x += 2 {
			o := x * 4
			r0, g0, b0 := int32(srow[o]), int32(srow[o+1]), int32(srow[o+2])
			r1, g1, b1 := int32(srow[o+4]), int32(srow[o+5]), int32(srow[o+6])
			yrow[x] = byte((11966*r0+40255*g0+4064*b0+32768)>>16 + 16)
			yrow[x+1] = byte((11966*r1+40255*g1+4064*b1+32768)>>16 + 16)
			sr := (r0 + r1) << 1
			sg := (g0 + g1) << 1
			sb := (b0 + b1) << 1
			uvrow[x] = byte((-1649*sr-5546*sg+7195*sb+32768)>>16 + 128)
			uvrow[x+1] = byte((7195*sr-6535*sg-660*sb+32768)>>16 + 128)
		}
		if evenW < w {
			o := evenW * 4
			r0, g0, b0 := int32(srow[o]), int32(srow[o+1]), int32(srow[o+2])
			yrow[evenW] = byte((11966*r0+40255*g0+4064*b0+32768)>>16 + 16)
			sr, sg, sb := r0<<2, g0<<2, b0<<2
			uvrow[evenW] = byte((-1649*sr-5546*sg+7195*sb+32768)>>16 + 128)
			uvrow[evenW+1] = byte((7195*sr-6535*sg-660*sb+32768)>>16 + 128)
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
