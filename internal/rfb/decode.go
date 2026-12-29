package rfb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/klauspost/compress/zlib"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// RFB encodings requested from the server.
const (
	EncodingRaw         int32 = 0
	EncodingCopyRect    int32 = 1
	EncodingZlib        int32 = 6
	EncodingZRLE        int32 = 16
	EncodingDesktopSize int32 = -223
	EncodingCursor      int32 = -239
)

// maxPooledZlibBuf caps compressed input buffer capacity retained in
// zlibReaderPool so occasional large rectangles do not pin oversized slices.
const maxPooledZlibBuf = 256 << 10

// pooledZlibReader pairs a bytes.Buffer with a klauspost/compress zlib reader.
// Passing *bytes.Buffer triggers klauspost/compress/flate's fast 64-bit
// huffmanFast path without reading ahead past Z_SYNC_FLUSH chunk boundaries,
// and keeping it separate from framebuffer ensures pooling never pins fb.pix.
type pooledZlibReader struct {
	buf bytes.Buffer
	zr  io.ReadCloser
}

var zlibReaderPool = sync.Pool{
	New: func() any { return new(pooledZlibReader) },
}

func readIntoBuffer(buf *bytes.Buffer, r io.Reader, n int) error {
	if n <= 0 {
		return nil
	}
	buf.Grow(n)
	dst := buf.AvailableBuffer()[:n]
	if _, err := io.ReadFull(r, dst); err != nil {
		return err
	}
	_, _ = buf.Write(dst)
	return nil
}

// zlibStream holds a persistent RFB zlib decoder across multiple rectangles.
type zlibStream struct {
	r *pooledZlibReader
}

func (z *zlibStream) feed(r io.Reader, n int) (io.Reader, error) {
	pr := z.r
	if pr == nil {
		pr = zlibReaderPool.Get().(*pooledZlibReader)
		pr.buf.Reset()
		if err := readIntoBuffer(&pr.buf, r, n); err != nil {
			z.recycle(pr)
			return nil, err
		}
		var err error
		if pr.zr == nil {
			pr.zr, err = zlib.NewReader(&pr.buf)
		} else {
			err = pr.zr.(zlib.Resetter).Reset(&pr.buf, nil)
		}
		if err != nil {
			// Discard reader state on header/reset failure.
			pr.zr = nil
			z.recycle(pr)
			return nil, fmt.Errorf("rfb: init zlib stream: %w", err)
		}
		z.r = pr
		return pr.zr, nil
	}
	if pr.buf.Len() == 0 {
		pr.buf.Reset()
	}
	if err := readIntoBuffer(&pr.buf, r, n); err != nil {
		return nil, err
	}
	return pr.zr, nil
}

func (z *zlibStream) recycle(pr *pooledZlibReader) {
	if pr.buf.Cap() > maxPooledZlibBuf {
		pr.buf = bytes.Buffer{}
	} else {
		pr.buf.Reset()
	}
	zlibReaderPool.Put(pr)
}

func (z *zlibStream) close() {
	if z.r != nil {
		pr := z.r
		z.r = nil
		if pr.zr != nil {
			_ = pr.zr.Close()
		}
		z.recycle(pr)
	}
}

// zrleReader buffers decompressed ZRLE bytes from a zlib.Reader so per-byte
// and per-pixel reads avoid per-call interface, flate, and adler32 overhead
// without reading ahead past the current rectangle's sync-flushed chunk.
type zrleReader struct {
	r   io.Reader
	buf [16384]byte
	pos int
	end int
	err error
}

func (z *zrleReader) reset(r io.Reader) {
	z.r = r
	z.pos = 0
	z.end = 0
	z.err = nil
}

func (z *zrleReader) fill() error {
	if z.err != nil {
		return z.err
	}
	for {
		n, err := z.r.Read(z.buf[:])
		if n > 0 {
			z.pos = 0
			z.end = n
			z.err = err
			return nil
		}
		if err != nil {
			z.err = err
			return err
		}
	}
}

func (z *zrleReader) readByte() (byte, error) {
	if z.pos < z.end {
		b := z.buf[z.pos]
		z.pos++
		return b, nil
	}
	if err := z.fill(); err != nil {
		return 0, err
	}
	b := z.buf[z.pos]
	z.pos++
	return b, nil
}

func (z *zrleReader) readCPixel32() (uint32, error) {
	if z.pos+3 <= z.end {
		b := z.buf[z.pos : z.pos+3]
		z.pos += 3
		return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | 0xFF000000, nil
	}
	b0, err := z.readByte()
	if err != nil {
		return 0, err
	}
	b1, err := z.readByte()
	if err != nil {
		if err == io.EOF {
			return 0, io.ErrUnexpectedEOF
		}
		return 0, err
	}
	b2, err := z.readByte()
	if err != nil {
		if err == io.EOF {
			return 0, io.ErrUnexpectedEOF
		}
		return 0, err
	}
	return uint32(b0) | uint32(b1)<<8 | uint32(b2)<<16 | 0xFF000000, nil
}

func (z *zrleReader) readRunLen() (int, error) {
	run := 1
	for {
		var b byte
		if z.pos < z.end {
			b = z.buf[z.pos]
			z.pos++
		} else {
			var err error
			b, err = z.readByte()
			if err != nil {
				return 0, err
			}
		}
		run += int(b)
		if b != 255 {
			return run, nil
		}
	}
}

func (z *zrleReader) readFull(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	copied := 0
	if z.pos < z.end {
		k := copy(p, z.buf[z.pos:z.end])
		z.pos += k
		copied += k
		p = p[k:]
		if len(p) == 0 {
			return nil
		}
	}
	if len(p) >= len(z.buf) {
		if z.err != nil {
			if z.err == io.EOF && copied > 0 {
				return io.ErrUnexpectedEOF
			}
			return z.err
		}
		_, err := io.ReadFull(z.r, p)
		if err == io.EOF && copied > 0 {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	for len(p) > 0 {
		if err := z.fill(); err != nil {
			if err == io.EOF && copied > 0 {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		k := copy(p, z.buf[z.pos:z.end])
		z.pos += k
		copied += k
		p = p[k:]
	}
	return nil
}

// framebuffer maintains the server's 32bpp BGRA image and persistent decoders.
type framebuffer struct {
	width  int
	height int
	pix    []byte // width * height * 4, BGRA

	zlibDec zlibStream
	zrleDec zlibStream
	zrleBuf zrleReader
	hdr     [12]byte
	pos     [4]byte
	scratch []byte
	tile    [64 * 64 * 4]byte
	rawTile [64 * 64 * 3]byte
}

func newFramebuffer(w, h int) *framebuffer {
	fb := &framebuffer{}
	fb.resize(w, h)
	return fb
}

func (fb *framebuffer) resize(w, h int) {
	fb.width, fb.height = w, h
	n := w * h * 4
	if cap(fb.pix) < n {
		fb.pix = make([]byte, n)
	} else {
		fb.pix = fb.pix[:n]
		clear(fb.pix)
	}
}

func (fb *framebuffer) close() {
	fb.zlibDec.close()
	fb.zrleDec.close()
}

func (fb *framebuffer) ensureScratch(n int) []byte {
	if cap(fb.scratch) < n {
		fb.scratch = make([]byte, n)
	}
	return fb.scratch[:n]
}

// decodeRect reads and applies one FramebufferUpdate rectangle. It reports
// whether pixel contents changed, whether the desktop resized, or a new cursor
// shape was decoded.
func (fb *framebuffer) decodeRect(r io.Reader) (dirty, resized bool, cursor *server.CursorShape, err error) {
	if _, err = io.ReadFull(r, fb.hdr[:]); err != nil {
		return false, false, nil, err
	}
	x := int(binary.BigEndian.Uint16(fb.hdr[0:2]))
	y := int(binary.BigEndian.Uint16(fb.hdr[2:4]))
	w := int(binary.BigEndian.Uint16(fb.hdr[4:6]))
	h := int(binary.BigEndian.Uint16(fb.hdr[6:8]))
	enc := int32(binary.BigEndian.Uint32(fb.hdr[8:12]))

	switch enc {
	case EncodingDesktopSize:
		fb.resize(w, h)
		return true, true, nil, nil

	case EncodingCursor:
		sh, err := decodeCursor(r, x, y, w, h)
		return false, false, sh, err

	case EncodingRaw:
		if err := fb.decodeRaw(r, x, y, w, h); err != nil {
			return false, false, nil, err
		}
		return true, false, nil, nil

	case EncodingCopyRect:
		if err := fb.decodeCopyRect(r, x, y, w, h); err != nil {
			return false, false, nil, err
		}
		return true, false, nil, nil

	case EncodingZlib:
		if err := fb.decodeZlib(r, x, y, w, h); err != nil {
			return false, false, nil, err
		}
		return true, false, nil, nil

	case EncodingZRLE:
		if err := fb.decodeZRLE(r, x, y, w, h); err != nil {
			return false, false, nil, err
		}
		return true, false, nil, nil

	default:
		return false, false, nil, fmt.Errorf("rfb: unsupported encoding %d", enc)
	}
}

func (fb *framebuffer) decodeRaw(r io.Reader, x, y, w, h int) error {
	rowBytes := w * 4
	if rowBytes == 0 || h == 0 {
		return nil
	}
	stride := fb.width * 4
	if x >= 0 && y >= 0 && x+w <= fb.width && y+h <= fb.height {
		if x == 0 && w == fb.width {
			_, err := io.ReadFull(r, fb.pix[y*stride:(y+h)*stride])
			return err
		}
		for dy := range h {
			off := (y+dy)*stride + x*4
			if _, err := io.ReadFull(r, fb.pix[off:off+rowBytes]); err != nil {
				return err
			}
		}
		return nil
	}
	row := fb.ensureScratch(rowBytes)
	for dy := range h {
		if _, err := io.ReadFull(r, row); err != nil {
			return err
		}
		fb.blitRow(x, y+dy, w, row, stride)
	}
	return nil
}

func (fb *framebuffer) blitRow(x, y, w int, row []byte, stride int) {
	if y < 0 || y >= fb.height || x >= fb.width || x+w <= 0 {
		return
	}
	srcOff := 0
	dstX := x
	copyW := w
	if dstX < 0 {
		srcOff = -dstX * 4
		copyW += dstX
		dstX = 0
	}
	if dstX+copyW > fb.width {
		copyW = fb.width - dstX
	}
	if copyW <= 0 {
		return
	}
	dstOff := y*stride + dstX*4
	copy(fb.pix[dstOff:dstOff+copyW*4], row[srcOff:srcOff+copyW*4])
}

func (fb *framebuffer) decodeCopyRect(r io.Reader, x, y, w, h int) error {
	if _, err := io.ReadFull(r, fb.pos[:]); err != nil {
		return err
	}
	srcX := int(binary.BigEndian.Uint16(fb.pos[0:2]))
	srcY := int(binary.BigEndian.Uint16(fb.pos[2:4]))
	if w <= 0 || h <= 0 {
		return nil
	}
	stride := fb.width * 4
	if srcX >= 0 && x >= 0 && srcX+w <= fb.width && x+w <= fb.width &&
		srcY >= 0 && y >= 0 && srcY+h <= fb.height && y+h <= fb.height {
		if x == 0 && srcX == 0 && w == fb.width {
			copy(fb.pix[y*stride:(y+h)*stride], fb.pix[srcY*stride:(srcY+h)*stride])
			return nil
		}
		rowBytes := w * 4
		if y > srcY {
			for dy := h - 1; dy >= 0; dy-- {
				sy, ty := (srcY+dy)*stride+srcX*4, (y+dy)*stride+x*4
				copy(fb.pix[ty:ty+rowBytes], fb.pix[sy:sy+rowBytes])
			}
		} else {
			for dy := range h {
				sy, ty := (srcY+dy)*stride+srcX*4, (y+dy)*stride+x*4
				copy(fb.pix[ty:ty+rowBytes], fb.pix[sy:sy+rowBytes])
			}
		}
		return nil
	}
	rowBuf := fb.ensureScratch(w * 4)

	copyLine := func(dy int) {
		sy, ty := srcY+dy, y+dy
		if sy < 0 || sy >= fb.height || ty < 0 || ty >= fb.height {
			return
		}
		if srcX < 0 || x < 0 || srcX+w > fb.width || x+w > fb.width {
			// Clamp line copy safely if server sends partial out-of-bounds.
			for dx := range w {
				sx, tx := srcX+dx, x+dx
				if sx < 0 || sx >= fb.width || tx < 0 || tx >= fb.width {
					continue
				}
				copy(rowBuf[dx*4:(dx+1)*4], fb.pix[sy*stride+sx*4:sy*stride+(sx+1)*4])
			}
			fb.blitRow(x, ty, w, rowBuf, stride)
			return
		}
		copy(fb.pix[ty*stride+x*4:ty*stride+(x+w)*4], fb.pix[sy*stride+srcX*4:sy*stride+(srcX+w)*4])
	}

	if y > srcY {
		for dy := h - 1; dy >= 0; dy-- {
			copyLine(dy)
		}
	} else {
		for dy := range h {
			copyLine(dy)
		}
	}
	return nil
}

func (fb *framebuffer) decodeZlib(r io.Reader, x, y, w, h int) error {
	if _, err := io.ReadFull(r, fb.pos[:]); err != nil {
		return err
	}
	length := binary.BigEndian.Uint32(fb.pos[:])
	if length == 0 {
		return nil
	}
	zr, err := fb.zlibDec.feed(r, int(length))
	if err != nil {
		return err
	}
	return fb.decodeRaw(zr, x, y, w, h)
}

func fillPixels32(dst []byte, c uint32) {
	n := len(dst)
	if n == 0 {
		return
	}
	_ = dst[n-1]
	c64 := uint64(c) | uint64(c)<<32
	i := 0
	for ; i+32 <= n; i += 32 {
		binary.LittleEndian.PutUint64(dst[i:], c64)
		binary.LittleEndian.PutUint64(dst[i+8:], c64)
		binary.LittleEndian.PutUint64(dst[i+16:], c64)
		binary.LittleEndian.PutUint64(dst[i+24:], c64)
	}
	for ; i+8 <= n; i += 8 {
		binary.LittleEndian.PutUint64(dst[i:], c64)
	}
	if i+4 <= n {
		binary.LittleEndian.PutUint32(dst[i:], c)
	}
}

func expandCPixels(dst, src []byte, pixels int) {
	if pixels <= 0 {
		return
	}
	_ = src[pixels*3-1]
	_ = dst[pixels*4-1]
	i := 0
	// Read 4 bytes per pixel safely while at least 1 pixel remains past the
	// last pixel in the group, writing 2 pixels per 64-bit store.
	for ; i+4 < pixels; i += 4 {
		si := i * 3
		di := i * 4
		p0 := binary.LittleEndian.Uint32(src[si:]) | 0xFF000000
		p1 := binary.LittleEndian.Uint32(src[si+3:]) | 0xFF000000
		p2 := binary.LittleEndian.Uint32(src[si+6:]) | 0xFF000000
		p3 := binary.LittleEndian.Uint32(src[si+9:]) | 0xFF000000
		binary.LittleEndian.PutUint64(dst[di:], uint64(p0)|uint64(p1)<<32)
		binary.LittleEndian.PutUint64(dst[di+8:], uint64(p2)|uint64(p3)<<32)
	}
	for ; i < pixels; i++ {
		si := i * 3
		di := i * 4
		binary.LittleEndian.PutUint32(dst[di:], uint32(src[si])|uint32(src[si+1])<<8|uint32(src[si+2])<<16|0xFF000000)
	}
}

func decodePackedRow(dRow, pRow []byte, tw, palSize, bitsPerPix int, palette *[128]uint32, pair1 *[4]uint64, pair2 *[16]uint64) error {
	if tw == 0 {
		return nil
	}
	_ = dRow[tw*4-1]
	_ = pRow[(tw*bitsPerPix+7)/8-1]
	switch bitsPerPix {
	case 4:
		if palSize == 16 {
			col := 0
			for ; col+8 <= tw; col += 8 {
				pb := col >> 1
				b0, b1, b2, b3 := pRow[pb], pRow[pb+1], pRow[pb+2], pRow[pb+3]
				o := col * 4
				binary.LittleEndian.PutUint64(dRow[o:], uint64(palette[b0>>4])|uint64(palette[b0&0x0F])<<32)
				binary.LittleEndian.PutUint64(dRow[o+8:], uint64(palette[b1>>4])|uint64(palette[b1&0x0F])<<32)
				binary.LittleEndian.PutUint64(dRow[o+16:], uint64(palette[b2>>4])|uint64(palette[b2&0x0F])<<32)
				binary.LittleEndian.PutUint64(dRow[o+24:], uint64(palette[b3>>4])|uint64(palette[b3&0x0F])<<32)
			}
			for ; col+2 <= tw; col += 2 {
				b := pRow[col>>1]
				binary.LittleEndian.PutUint64(dRow[col*4:], uint64(palette[b>>4])|uint64(palette[b&0x0F])<<32)
			}
			if col < tw {
				binary.LittleEndian.PutUint32(dRow[col*4:], palette[pRow[col>>1]>>4])
			}
			return nil
		}
		for col := 0; col < tw; col += 2 {
			b := pRow[col>>1]
			hi := int(b >> 4)
			if hi >= palSize {
				return errors.New("rfb: ZRLE palette index out of range")
			}
			binary.LittleEndian.PutUint32(dRow[col*4:], palette[hi])
			if col+1 < tw {
				lo := int(b & 0x0F)
				if lo >= palSize {
					return errors.New("rfb: ZRLE palette index out of range")
				}
				binary.LittleEndian.PutUint32(dRow[(col+1)*4:], palette[lo])
			}
		}
		return nil

	case 2:
		if palSize == 4 {
			col := 0
			for ; col+4 <= tw; col += 4 {
				b := pRow[col>>2]
				o := col * 4
				binary.LittleEndian.PutUint64(dRow[o:], pair2[b>>4])
				binary.LittleEndian.PutUint64(dRow[o+8:], pair2[b&0x0F])
			}
			if col < tw {
				b := pRow[col>>2]
				for shift := 6; col < tw; col, shift = col+1, shift-2 {
					binary.LittleEndian.PutUint32(dRow[col*4:], palette[(b>>shift)&3])
				}
			}
			return nil
		}
		col := 0
		for ; col+4 <= tw; col += 4 {
			b := pRow[col>>2]
			i0, i1, i2, i3 := int(b>>6), int((b>>4)&3), int((b>>2)&3), int(b&3)
			if i0 >= palSize || i1 >= palSize || i2 >= palSize || i3 >= palSize {
				return errors.New("rfb: ZRLE palette index out of range")
			}
			o := col * 4
			binary.LittleEndian.PutUint64(dRow[o:], uint64(palette[i0])|uint64(palette[i1])<<32)
			binary.LittleEndian.PutUint64(dRow[o+8:], uint64(palette[i2])|uint64(palette[i3])<<32)
		}
		if col < tw {
			b := pRow[col>>2]
			for shift := 6; col < tw; col, shift = col+1, shift-2 {
				idx := int((b >> shift) & 3)
				if idx >= palSize {
					return errors.New("rfb: ZRLE palette index out of range")
				}
				binary.LittleEndian.PutUint32(dRow[col*4:], palette[idx])
			}
		}
		return nil

	default: // bitsPerPix == 1 (palSize == 2)
		c0, c1 := palette[0], palette[1]
		col := 0
		for ; col+8 <= tw; col += 8 {
			b := pRow[col>>3]
			o := col * 4
			binary.LittleEndian.PutUint64(dRow[o:], pair1[b>>6])
			binary.LittleEndian.PutUint64(dRow[o+8:], pair1[(b>>4)&3])
			binary.LittleEndian.PutUint64(dRow[o+16:], pair1[(b>>2)&3])
			binary.LittleEndian.PutUint64(dRow[o+24:], pair1[b&3])
		}
		if col < tw {
			b := pRow[col>>3]
			for shift := 7; col < tw; col, shift = col+1, shift-1 {
				if (b>>shift)&1 != 0 {
					binary.LittleEndian.PutUint32(dRow[col*4:], c1)
				} else {
					binary.LittleEndian.PutUint32(dRow[col*4:], c0)
				}
			}
		}
		return nil
	}
}

// decodeZRLE decodes RFC 6143 §7.7.6 ZRLE tiles using 3-byte little-endian
// CPixels ([B, G, R]) matching our 32bpp depth-24 BGRA SetPixelFormat.
func (fb *framebuffer) decodeZRLE(r io.Reader, x, y, w, h int) error {
	if _, err := io.ReadFull(r, fb.pos[:]); err != nil {
		return err
	}
	length := binary.BigEndian.Uint32(fb.pos[:])
	if length == 0 {
		return nil
	}
	zr, err := fb.zrleDec.feed(r, int(length))
	if err != nil {
		return err
	}
	fb.zrleBuf.reset(zr)
	zb := &fb.zrleBuf

	var (
		palette [128]uint32
		pair1   [4]uint64
		pair2   [16]uint64
	)
	tile := fb.tile[:]
	rawTile := fb.rawTile[:]

	readPalette := func(n int) error {
		buf := rawTile[:n*3]
		if err := zb.readFull(buf); err != nil {
			return err
		}
		for i := range n {
			o := i * 3
			palette[i] = uint32(buf[o]) | uint32(buf[o+1])<<8 | uint32(buf[o+2])<<16 | 0xFF000000
		}
		return nil
	}

	stride := fb.width * 4
	inBounds := x >= 0 && y >= 0 && x+w <= fb.width && y+h <= fb.height
	for ty := 0; ty < h; ty += 64 {
		th := min(64, h-ty)
		for tx := 0; tx < w; tx += 64 {
			tw := min(64, w-tx)
			sub, err := zb.readByte()
			if err != nil {
				return err
			}
			pixels := tw * th

			switch {
			case sub == 0: // Raw
				buf := rawTile[:pixels*3]
				if err := zb.readFull(buf); err != nil {
					return err
				}
				if inBounds {
					tw3, tw4 := tw*3, tw*4
					base := (y+ty)*stride + (x+tx)*4
					for row := range th {
						expandCPixels(fb.pix[base+row*stride:base+row*stride+tw4], buf[row*tw3:(row+1)*tw3], tw)
					}
					continue
				}
				expandCPixels(tile[:pixels*4], buf, pixels)

			case sub == 1: // Solid
				c, err := zb.readCPixel32()
				if err != nil {
					return err
				}
				if inBounds {
					tw4 := tw * 4
					base := (y+ty)*stride + (x+tx)*4
					first := fb.pix[base : base+tw4]
					fillPixels32(first, c)
					for row := 1; row < th; row++ {
						off := base + row*stride
						copy(fb.pix[off:off+tw4], first)
					}
					continue
				}
				fillPixels32(tile[:pixels*4], c)

			case sub >= 2 && sub <= 16: // Packed palette
				palSize := int(sub)
				if err := readPalette(palSize); err != nil {
					return err
				}
				bitsPerPix := 4
				switch {
				case palSize == 2:
					bitsPerPix = 1
					c0, c1 := uint64(palette[0]), uint64(palette[1])
					pair1[0] = c0 | c0<<32
					pair1[1] = c0 | c1<<32
					pair1[2] = c1 | c0<<32
					pair1[3] = c1 | c1<<32
				case palSize <= 4:
					bitsPerPix = 2
					if palSize == 4 {
						for a := range 4 {
							pa := uint64(palette[a])
							for b := range 4 {
								pair2[a<<2|b] = pa | uint64(palette[b])<<32
							}
						}
					}
				}
				rowBytes := (tw*bitsPerPix + 7) / 8
				packed := rawTile[:th*rowBytes]
				if err := zb.readFull(packed); err != nil {
					return err
				}
				if inBounds {
					tw4 := tw * 4
					base := (y+ty)*stride + (x+tx)*4
					for row := range th {
						off := base + row*stride
						if err := decodePackedRow(fb.pix[off:off+tw4], packed[row*rowBytes:(row+1)*rowBytes], tw, palSize, bitsPerPix, &palette, &pair1, &pair2); err != nil {
							return err
						}
					}
					continue
				}
				dst := tile[:pixels*4]
				for row := range th {
					if err := decodePackedRow(dst[row*tw*4:(row+1)*tw*4], packed[row*rowBytes:(row+1)*rowBytes], tw, palSize, bitsPerPix, &palette, &pair1, &pair2); err != nil {
						return err
					}
				}

			case sub == 128: // Plain RLE
				_ = tile[pixels*4-1]
				pos := 0
				buf := zb.buf[:zb.end]
				zp := zb.pos
				for pos < pixels {
					var c uint32
					var run int
					if zp+4 <= len(buf) && buf[zp+3] != 255 {
						b := buf[zp : zp+4]
						zp += 4
						c = uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | 0xFF000000
						run = 1 + int(b[3])
					} else {
						zb.pos = zp
						c, err = zb.readCPixel32()
						if err != nil {
							return err
						}
						run, err = zb.readRunLen()
						if err != nil {
							return err
						}
						buf = zb.buf[:zb.end]
						zp = zb.pos
					}
					if pos+run > pixels {
						zb.pos = zp
						return errors.New("rfb: ZRLE plain RLE overflow")
					}
					if run == 1 {
						binary.LittleEndian.PutUint32(tile[pos*4:], c)
					} else {
						fillPixels32(tile[pos*4:(pos+run)*4], c)
					}
					pos += run
				}
				zb.pos = zp

			case sub >= 130: // Palette RLE
				palSize := int(sub - 128)
				if err := readPalette(palSize); err != nil {
					return err
				}
				_ = tile[pixels*4-1]
				pos := 0
				buf := zb.buf[:zb.end]
				zp := zb.pos
				for pos < pixels {
					var idxByte byte
					if zp < len(buf) {
						idxByte = buf[zp]
						zp++
					} else {
						zb.pos = zp
						idxByte, err = zb.readByte()
						if err != nil {
							return err
						}
						buf = zb.buf[:zb.end]
						zp = zb.pos
					}
					idx := int(idxByte & 0x7F)
					if idx >= palSize {
						zb.pos = zp
						return errors.New("rfb: ZRLE palette RLE index out of range")
					}
					run := 1
					if idxByte&0x80 != 0 {
						if zp < len(buf) && buf[zp] != 255 {
							run = 1 + int(buf[zp])
							zp++
						} else {
							zb.pos = zp
							run, err = zb.readRunLen()
							if err != nil {
								return err
							}
							buf = zb.buf[:zb.end]
							zp = zb.pos
						}
					}
					if pos+run > pixels {
						zb.pos = zp
						return errors.New("rfb: ZRLE palette RLE overflow")
					}
					c := palette[idx]
					if run == 1 {
						binary.LittleEndian.PutUint32(tile[pos*4:], c)
					} else {
						fillPixels32(tile[pos*4:(pos+run)*4], c)
					}
					pos += run
				}
				zb.pos = zp

			default:
				return fmt.Errorf("rfb: invalid ZRLE subencoding %d", sub)
			}

			if inBounds {
				tw4 := tw * 4
				base := (y+ty)*stride + (x+tx)*4
				for row := range th {
					off := base + row*stride
					copy(fb.pix[off:off+tw4], tile[row*tw4:(row+1)*tw4])
				}
			} else {
				for row := range th {
					fb.blitRow(x+tx, y+ty+row, tw, tile[row*tw*4:(row+1)*tw*4], stride)
				}
			}
		}
	}
	return nil
}

var cursorMaskPool = sync.Pool{
	New: func() any { return new([512]byte) },
}

// decodeCursor decodes an RFB Cursor (-239) pseudo-encoding rectangle into a
// straight-RGBA server.CursorShape.
func decodeCursor(r io.Reader, hotX, hotY, w, h int) (*server.CursorShape, error) {
	if w <= 0 || h <= 0 {
		return &server.CursorShape{}, nil
	}
	pix := make([]byte, w*h*4)
	if _, err := io.ReadFull(r, pix); err != nil {
		return nil, err
	}
	maskStride := (w + 7) / 8
	maskBytes := maskStride * h
	var mask []byte
	if maskBytes <= 512 {
		mp := cursorMaskPool.Get().(*[512]byte)
		mask = mp[:maskBytes]
		defer cursorMaskPool.Put(mp)
	} else {
		mask = make([]byte, maskBytes)
	}
	if _, err := io.ReadFull(r, mask); err != nil {
		return nil, err
	}
	_ = pix[len(pix)-1]
	_ = mask[len(mask)-1]
	fullBytes := w >> 3
	for y := range h {
		mRow := mask[y*maskStride : (y+1)*maskStride]
		pRow := pix[y*w*4 : (y+1)*w*4]
		for bi := range fullBytes {
			mb := mRow[bi]
			o := bi * 32
			switch mb {
			case 0x00:
				binary.LittleEndian.PutUint64(pRow[o:], 0)
				binary.LittleEndian.PutUint64(pRow[o+8:], 0)
				binary.LittleEndian.PutUint64(pRow[o+16:], 0)
				binary.LittleEndian.PutUint64(pRow[o+24:], 0)
			case 0xFF:
				v0 := binary.LittleEndian.Uint64(pRow[o:])
				v1 := binary.LittleEndian.Uint64(pRow[o+8:])
				v2 := binary.LittleEndian.Uint64(pRow[o+16:])
				v3 := binary.LittleEndian.Uint64(pRow[o+24:])
				binary.LittleEndian.PutUint64(pRow[o:], (v0&0x0000FF000000FF00)|((v0&0x000000FF000000FF)<<16)|((v0&0x00FF000000FF0000)>>16)|0xFF000000FF000000)
				binary.LittleEndian.PutUint64(pRow[o+8:], (v1&0x0000FF000000FF00)|((v1&0x000000FF000000FF)<<16)|((v1&0x00FF000000FF0000)>>16)|0xFF000000FF000000)
				binary.LittleEndian.PutUint64(pRow[o+16:], (v2&0x0000FF000000FF00)|((v2&0x000000FF000000FF)<<16)|((v2&0x00FF000000FF0000)>>16)|0xFF000000FF000000)
				binary.LittleEndian.PutUint64(pRow[o+24:], (v3&0x0000FF000000FF00)|((v3&0x000000FF000000FF)<<16)|((v3&0x00FF000000FF0000)>>16)|0xFF000000FF000000)
			default:
				for bit := byte(0x80); bit != 0; bit >>= 1 {
					if mb&bit != 0 {
						v := binary.LittleEndian.Uint32(pRow[o:])
						binary.LittleEndian.PutUint32(pRow[o:], (v&0x0000FF00)|((v&0x000000FF)<<16)|((v&0x00FF0000)>>16)|0xFF000000)
					} else {
						binary.LittleEndian.PutUint32(pRow[o:], 0)
					}
					o += 4
				}
			}
		}
		if x := fullBytes << 3; x < w {
			mb := mRow[fullBytes]
			for bit := byte(0x80); x < w; x, bit = x+1, bit>>1 {
				o := x * 4
				if mb&bit != 0 {
					v := binary.LittleEndian.Uint32(pRow[o:])
					binary.LittleEndian.PutUint32(pRow[o:], (v&0x0000FF00)|((v&0x000000FF)<<16)|((v&0x00FF0000)>>16)|0xFF000000)
				} else {
					binary.LittleEndian.PutUint32(pRow[o:], 0)
				}
			}
		}
	}
	return &server.CursorShape{
		Width:  w,
		Height: h,
		HotX:   max(0, min(hotX, w-1)),
		HotY:   max(0, min(hotY, h-1)),
		Pixels: pix,
	}, nil
}
