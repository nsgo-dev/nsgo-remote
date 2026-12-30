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
	buf [32768]byte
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

func (z *zrleReader) nextSlice(n int, fallback []byte) ([]byte, error) {
	if z.pos+n <= z.end {
		s := z.buf[z.pos : z.pos+n]
		z.pos += n
		return s, nil
	}
	buf := fallback[:n]
	if err := z.readFull(buf); err != nil {
		return nil, err
	}
	return buf, nil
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
	pair4   [256]uint64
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
	c64 := uint64(c) | uint64(c)<<32
	for len(dst) >= 64 {
		_ = dst[63]
		binary.LittleEndian.PutUint64(dst[0:], c64)
		binary.LittleEndian.PutUint64(dst[8:], c64)
		binary.LittleEndian.PutUint64(dst[16:], c64)
		binary.LittleEndian.PutUint64(dst[24:], c64)
		binary.LittleEndian.PutUint64(dst[32:], c64)
		binary.LittleEndian.PutUint64(dst[40:], c64)
		binary.LittleEndian.PutUint64(dst[48:], c64)
		binary.LittleEndian.PutUint64(dst[56:], c64)
		dst = dst[64:]
	}
	for len(dst) >= 32 {
		_ = dst[31]
		binary.LittleEndian.PutUint64(dst[0:], c64)
		binary.LittleEndian.PutUint64(dst[8:], c64)
		binary.LittleEndian.PutUint64(dst[16:], c64)
		binary.LittleEndian.PutUint64(dst[24:], c64)
		dst = dst[32:]
	}
	for len(dst) >= 8 {
		binary.LittleEndian.PutUint64(dst, c64)
		dst = dst[8:]
	}
	if len(dst) >= 4 {
		binary.LittleEndian.PutUint32(dst, c)
	}
}

func expandCPixels(dst, src []byte, pixels int) {
	if pixels <= 0 {
		return
	}
	s := src[:pixels*3]
	d := dst[:pixels*4]
	// Pack 2 24-bit CPixels per 64-bit load while at least 2 bytes remain past
	// the last pair in each group, writing 8 pixels per iteration.
	for len(s) >= 26 && len(d) >= 32 {
		_ = s[25]
		_ = d[31]
		w0 := binary.LittleEndian.Uint64(s[0:])
		w1 := binary.LittleEndian.Uint64(s[6:])
		w2 := binary.LittleEndian.Uint64(s[12:])
		w3 := binary.LittleEndian.Uint64(s[18:])
		binary.LittleEndian.PutUint64(d[0:], (w0&0x00FFFFFF)|((w0<<8)&0x00FFFFFF00000000)|0xFF000000FF000000)
		binary.LittleEndian.PutUint64(d[8:], (w1&0x00FFFFFF)|((w1<<8)&0x00FFFFFF00000000)|0xFF000000FF000000)
		binary.LittleEndian.PutUint64(d[16:], (w2&0x00FFFFFF)|((w2<<8)&0x00FFFFFF00000000)|0xFF000000FF000000)
		binary.LittleEndian.PutUint64(d[24:], (w3&0x00FFFFFF)|((w3<<8)&0x00FFFFFF00000000)|0xFF000000FF000000)
		s = s[24:]
		d = d[32:]
	}
	for len(s) >= 8 && len(d) >= 8 {
		w := binary.LittleEndian.Uint64(s)
		binary.LittleEndian.PutUint64(d, (w&0x00FFFFFF)|((w<<8)&0x00FFFFFF00000000)|0xFF000000FF000000)
		s = s[6:]
		d = d[8:]
	}
	for len(s) >= 3 && len(d) >= 4 {
		binary.LittleEndian.PutUint32(d, uint32(s[0])|uint32(s[1])<<8|uint32(s[2])<<16|0xFF000000)
		s = s[3:]
		d = d[4:]
	}
}

func decodePackedRow(dRow, pRow []byte, tw, palSize, bitsPerPix int, palette *[128]uint32, pair1 *[4]uint64, pair2 *[16]uint64, pair4 *[256]uint64) error {
	if tw == 0 {
		return nil
	}
	d := dRow[:tw*4]
	p := pRow[:(tw*bitsPerPix+7)/8]
	switch bitsPerPix {
	case 4:
		if palSize == 16 {
			if pair4 != nil {
				for len(d) >= 32 && len(p) >= 4 {
					_ = d[31]
					_ = p[3]
					binary.LittleEndian.PutUint64(d[0:], pair4[p[0]])
					binary.LittleEndian.PutUint64(d[8:], pair4[p[1]])
					binary.LittleEndian.PutUint64(d[16:], pair4[p[2]])
					binary.LittleEndian.PutUint64(d[24:], pair4[p[3]])
					d = d[32:]
					p = p[4:]
				}
				for len(d) >= 8 && len(p) >= 1 {
					binary.LittleEndian.PutUint64(d, pair4[p[0]])
					d = d[8:]
					p = p[1:]
				}
				if len(d) >= 4 && len(p) >= 1 {
					binary.LittleEndian.PutUint32(d, palette[p[0]>>4])
				}
				return nil
			}
			for len(d) >= 32 && len(p) >= 4 {
				_ = d[31]
				_ = p[3]
				b0, b1, b2, b3 := p[0], p[1], p[2], p[3]
				binary.LittleEndian.PutUint64(d[0:], uint64(palette[b0>>4])|uint64(palette[b0&0x0F])<<32)
				binary.LittleEndian.PutUint64(d[8:], uint64(palette[b1>>4])|uint64(palette[b1&0x0F])<<32)
				binary.LittleEndian.PutUint64(d[16:], uint64(palette[b2>>4])|uint64(palette[b2&0x0F])<<32)
				binary.LittleEndian.PutUint64(d[24:], uint64(palette[b3>>4])|uint64(palette[b3&0x0F])<<32)
				d = d[32:]
				p = p[4:]
			}
			for len(d) >= 8 && len(p) >= 1 {
				b := p[0]
				binary.LittleEndian.PutUint64(d, uint64(palette[b>>4])|uint64(palette[b&0x0F])<<32)
				d = d[8:]
				p = p[1:]
			}
			if len(d) >= 4 && len(p) >= 1 {
				binary.LittleEndian.PutUint32(d, palette[p[0]>>4])
			}
			return nil
		}
		for col := 0; col < tw; col += 2 {
			b := p[col>>1]
			hi := int(b >> 4)
			if hi >= palSize {
				return errors.New("rfb: ZRLE palette index out of range")
			}
			binary.LittleEndian.PutUint32(d[col*4:], palette[hi])
			if col+1 < tw {
				lo := int(b & 0x0F)
				if lo >= palSize {
					return errors.New("rfb: ZRLE palette index out of range")
				}
				binary.LittleEndian.PutUint32(d[(col+1)*4:], palette[lo])
			}
		}
		return nil

	case 2:
		if palSize == 4 {
			for len(d) >= 64 && len(p) >= 4 {
				_ = d[63]
				_ = p[3]
				b0, b1, b2, b3 := p[0], p[1], p[2], p[3]
				binary.LittleEndian.PutUint64(d[0:], pair2[b0>>4])
				binary.LittleEndian.PutUint64(d[8:], pair2[b0&0x0F])
				binary.LittleEndian.PutUint64(d[16:], pair2[b1>>4])
				binary.LittleEndian.PutUint64(d[24:], pair2[b1&0x0F])
				binary.LittleEndian.PutUint64(d[32:], pair2[b2>>4])
				binary.LittleEndian.PutUint64(d[40:], pair2[b2&0x0F])
				binary.LittleEndian.PutUint64(d[48:], pair2[b3>>4])
				binary.LittleEndian.PutUint64(d[56:], pair2[b3&0x0F])
				d = d[64:]
				p = p[4:]
			}
			for len(d) >= 16 && len(p) >= 1 {
				_ = d[15]
				b := p[0]
				binary.LittleEndian.PutUint64(d[0:], pair2[b>>4])
				binary.LittleEndian.PutUint64(d[8:], pair2[b&0x0F])
				d = d[16:]
				p = p[1:]
			}
			if len(d) >= 4 && len(p) >= 1 {
				b := p[0]
				for shift := 6; len(d) >= 4; shift -= 2 {
					binary.LittleEndian.PutUint32(d, palette[(b>>shift)&3])
					d = d[4:]
				}
			}
			return nil
		}
		col := 0
		for ; col+4 <= tw; col += 4 {
			b := p[col>>2]
			i0, i1, i2, i3 := int(b>>6), int((b>>4)&3), int((b>>2)&3), int(b&3)
			if i0 >= palSize || i1 >= palSize || i2 >= palSize || i3 >= palSize {
				return errors.New("rfb: ZRLE palette index out of range")
			}
			o := col * 4
			binary.LittleEndian.PutUint64(d[o:], uint64(palette[i0])|uint64(palette[i1])<<32)
			binary.LittleEndian.PutUint64(d[o+8:], uint64(palette[i2])|uint64(palette[i3])<<32)
		}
		if col < tw {
			b := p[col>>2]
			for shift := 6; col < tw; col, shift = col+1, shift-2 {
				idx := int((b >> shift) & 3)
				if idx >= palSize {
					return errors.New("rfb: ZRLE palette index out of range")
				}
				binary.LittleEndian.PutUint32(d[col*4:], palette[idx])
			}
		}
		return nil

	default: // bitsPerPix == 1 (palSize == 2)
		c0, c1 := palette[0], palette[1]
		for len(d) >= 64 && len(p) >= 2 {
			_ = d[63]
			_ = p[1]
			b0, b1 := p[0], p[1]
			binary.LittleEndian.PutUint64(d[0:], pair1[b0>>6])
			binary.LittleEndian.PutUint64(d[8:], pair1[(b0>>4)&3])
			binary.LittleEndian.PutUint64(d[16:], pair1[(b0>>2)&3])
			binary.LittleEndian.PutUint64(d[24:], pair1[b0&3])
			binary.LittleEndian.PutUint64(d[32:], pair1[b1>>6])
			binary.LittleEndian.PutUint64(d[40:], pair1[(b1>>4)&3])
			binary.LittleEndian.PutUint64(d[48:], pair1[(b1>>2)&3])
			binary.LittleEndian.PutUint64(d[56:], pair1[b1&3])
			d = d[64:]
			p = p[2:]
		}
		for len(d) >= 32 && len(p) >= 1 {
			_ = d[31]
			b := p[0]
			binary.LittleEndian.PutUint64(d[0:], pair1[b>>6])
			binary.LittleEndian.PutUint64(d[8:], pair1[(b>>4)&3])
			binary.LittleEndian.PutUint64(d[16:], pair1[(b>>2)&3])
			binary.LittleEndian.PutUint64(d[24:], pair1[b&3])
			d = d[32:]
			p = p[1:]
		}
		if len(d) >= 4 && len(p) >= 1 {
			b := p[0]
			for shift := 7; len(d) >= 4; shift-- {
				if (b>>shift)&1 != 0 {
					binary.LittleEndian.PutUint32(d, c1)
				} else {
					binary.LittleEndian.PutUint32(d, c0)
				}
				d = d[4:]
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
		buf, err := zb.nextSlice(n*3, rawTile)
		if err != nil {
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
				buf, err := zb.nextSlice(pixels*3, rawTile)
				if err != nil {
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
				var p4 *[256]uint64
				if palSize == 16 && th*rowBytes >= 128 {
					p4 = &fb.pair4
					for a := range 16 {
						pa := uint64(palette[a])
						row := p4[a*16 : a*16+16]
						for b := range 16 {
							row[b] = pa | uint64(palette[b])<<32
						}
					}
				}
				packed, err := zb.nextSlice(th*rowBytes, rawTile)
				if err != nil {
					return err
				}
				if inBounds {
					tw4 := tw * 4
					base := (y+ty)*stride + (x+tx)*4
					for row := range th {
						off := base + row*stride
						if err := decodePackedRow(fb.pix[off:off+tw4], packed[row*rowBytes:(row+1)*rowBytes], tw, palSize, bitsPerPix, &palette, &pair1, &pair2, p4); err != nil {
							return err
						}
					}
					continue
				}
				dst := tile[:pixels*4]
				for row := range th {
					if err := decodePackedRow(dst[row*tw*4:(row+1)*tw*4], packed[row*rowBytes:(row+1)*rowBytes], tw, palSize, bitsPerPix, &palette, &pair1, &pair2, p4); err != nil {
						return err
					}
				}

			case sub == 128: // Plain RLE
				pos := 0
				buf := zb.buf[:zb.end]
				zp := zb.pos
				if inBounds {
					tw4 := tw * 4
					rowOff := (y+ty)*stride + (x+tx)*4
					rowPix := fb.pix[rowOff : rowOff+tw4]
					row, col := 0, 0
					for pos < pixels {
						var c uint32
						var run int
						if zp+4 <= len(buf) {
							w32 := binary.LittleEndian.Uint32(buf[zp:])
							if b3 := w32 >> 24; b3 != 255 {
								zp += 4
								c = w32 | 0xFF000000
								run = 1 + int(b3)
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
						pos += run
						if col+run <= tw {
							if run == 1 {
								binary.LittleEndian.PutUint32(rowPix[col*4:], c)
							} else {
								fillPixels32(rowPix[col*4:(col+run)*4], c)
							}
							col += run
							if col == tw {
								col = 0
								row++
								if row < th {
									rowOff += stride
									rowPix = fb.pix[rowOff : rowOff+tw4]
								}
							}
						} else {
							rem := run
							if col > 0 {
								take := tw - col
								if take == 1 {
									binary.LittleEndian.PutUint32(rowPix[col*4:], c)
								} else {
									fillPixels32(rowPix[col*4:tw4], c)
								}
								rem -= take
								col = 0
								row++
								if row < th {
									rowOff += stride
									rowPix = fb.pix[rowOff : rowOff+tw4]
								}
							}
							if rem >= tw {
								fillPixels32(rowPix, c)
								first := rowPix
								rem -= tw
								row++
								if row < th {
									rowOff += stride
									rowPix = fb.pix[rowOff : rowOff+tw4]
								}
								for rem >= tw {
									copy(rowPix, first)
									rem -= tw
									row++
									if row < th {
										rowOff += stride
										rowPix = fb.pix[rowOff : rowOff+tw4]
									}
								}
							}
							if rem > 0 {
								if rem == 1 {
									binary.LittleEndian.PutUint32(rowPix[0:], c)
								} else {
									fillPixels32(rowPix[:rem*4], c)
								}
								col = rem
							}
						}
					}
					zb.pos = zp
					continue
				}
				_ = tile[pixels*4-1]
				for pos < pixels {
					var c uint32
					var run int
					if zp+4 <= len(buf) {
						w32 := binary.LittleEndian.Uint32(buf[zp:])
						if b3 := w32 >> 24; b3 != 255 {
							zp += 4
							c = w32 | 0xFF000000
							run = 1 + int(b3)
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
				pos := 0
				buf := zb.buf[:zb.end]
				zp := zb.pos
				if inBounds {
					tw4 := tw * 4
					rowOff := (y+ty)*stride + (x+tx)*4
					rowPix := fb.pix[rowOff : rowOff+tw4]
					row, col := 0, 0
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
						pos += run
						c := palette[idx]
						if col+run <= tw {
							if run == 1 {
								binary.LittleEndian.PutUint32(rowPix[col*4:], c)
							} else {
								fillPixels32(rowPix[col*4:(col+run)*4], c)
							}
							col += run
							if col == tw {
								col = 0
								row++
								if row < th {
									rowOff += stride
									rowPix = fb.pix[rowOff : rowOff+tw4]
								}
							}
						} else {
							rem := run
							if col > 0 {
								take := tw - col
								if take == 1 {
									binary.LittleEndian.PutUint32(rowPix[col*4:], c)
								} else {
									fillPixels32(rowPix[col*4:tw4], c)
								}
								rem -= take
								col = 0
								row++
								if row < th {
									rowOff += stride
									rowPix = fb.pix[rowOff : rowOff+tw4]
								}
							}
							if rem >= tw {
								fillPixels32(rowPix, c)
								first := rowPix
								rem -= tw
								row++
								if row < th {
									rowOff += stride
									rowPix = fb.pix[rowOff : rowOff+tw4]
								}
								for rem >= tw {
									copy(rowPix, first)
									rem -= tw
									row++
									if row < th {
										rowOff += stride
										rowPix = fb.pix[rowOff : rowOff+tw4]
									}
								}
							}
							if rem > 0 {
								if rem == 1 {
									binary.LittleEndian.PutUint32(rowPix[0:], c)
								} else {
									fillPixels32(rowPix[:rem*4], c)
								}
								col = rem
							}
						}
					}
					zb.pos = zp
					continue
				}
				_ = tile[pixels*4-1]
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

// cursorMask2 maps a 2-bit RFB cursor mask pair (MSB=pixel 0, LSB=pixel 1)
// to a 64-bit little-endian pixel mask for branchless 8-pixel conversion.
var cursorMask2 = [4]uint64{
	0x0000000000000000,
	0xFFFFFFFF00000000,
	0x00000000FFFFFFFF,
	0xFFFFFFFFFFFFFFFF,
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
				v0 := binary.LittleEndian.Uint64(pRow[o:])
				v1 := binary.LittleEndian.Uint64(pRow[o+8:])
				v2 := binary.LittleEndian.Uint64(pRow[o+16:])
				v3 := binary.LittleEndian.Uint64(pRow[o+24:])
				binary.LittleEndian.PutUint64(pRow[o:], ((v0&0x0000FF000000FF00)|((v0&0x000000FF000000FF)<<16)|((v0&0x00FF000000FF0000)>>16)|0xFF000000FF000000)&cursorMask2[mb>>6])
				binary.LittleEndian.PutUint64(pRow[o+8:], ((v1&0x0000FF000000FF00)|((v1&0x000000FF000000FF)<<16)|((v1&0x00FF000000FF0000)>>16)|0xFF000000FF000000)&cursorMask2[(mb>>4)&3])
				binary.LittleEndian.PutUint64(pRow[o+16:], ((v2&0x0000FF000000FF00)|((v2&0x000000FF000000FF)<<16)|((v2&0x00FF000000FF0000)>>16)|0xFF000000FF000000)&cursorMask2[(mb>>2)&3])
				binary.LittleEndian.PutUint64(pRow[o+24:], ((v3&0x0000FF000000FF00)|((v3&0x000000FF000000FF)<<16)|((v3&0x00FF000000FF0000)>>16)|0xFF000000FF000000)&cursorMask2[mb&3])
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
