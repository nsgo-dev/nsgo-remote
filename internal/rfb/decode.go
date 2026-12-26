package rfb

import (
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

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

// byteQueue feeds compressed chunks into a persistent zlib.Reader while
// implementing io.ByteReader so compress/flate never reads ahead past the
// current chunk boundary.
type byteQueue struct {
	buf []byte
	off int
}

func (q *byteQueue) appendFrom(r io.Reader, n int) error {
	if q.off == len(q.buf) {
		q.buf = q.buf[:0]
		q.off = 0
	}
	if cap(q.buf)-len(q.buf) < n {
		rem := len(q.buf) - q.off
		if cap(q.buf) >= rem+n {
			copy(q.buf, q.buf[q.off:])
			q.buf = q.buf[:rem]
			q.off = 0
		} else {
			newCap := max(rem+n, cap(q.buf)*2)
			fresh := make([]byte, rem, newCap)
			copy(fresh, q.buf[q.off:])
			q.buf = fresh
			q.off = 0
		}
	}
	start := len(q.buf)
	q.buf = q.buf[:start+n]
	_, err := io.ReadFull(r, q.buf[start:])
	return err
}

func (q *byteQueue) Read(p []byte) (int, error) {
	if q.off >= len(q.buf) {
		return 0, io.EOF
	}
	n := copy(p, q.buf[q.off:])
	q.off += n
	if q.off == len(q.buf) {
		q.buf = q.buf[:0]
		q.off = 0
	}
	return n, nil
}

func (q *byteQueue) ReadByte() (byte, error) {
	if q.off >= len(q.buf) {
		return 0, io.EOF
	}
	b := q.buf[q.off]
	q.off++
	if q.off == len(q.buf) {
		q.buf = q.buf[:0]
		q.off = 0
	}
	return b, nil
}

// zlibStream holds a persistent RFB zlib decoder across multiple rectangles.
type zlibStream struct {
	q  byteQueue
	zr io.ReadCloser
}

func (z *zlibStream) feed(r io.Reader, n int) (io.Reader, error) {
	if err := z.q.appendFrom(r, n); err != nil {
		return nil, err
	}
	if z.zr == nil {
		zr, err := zlib.NewReader(&z.q)
		if err != nil {
			return nil, fmt.Errorf("rfb: init zlib stream: %w", err)
		}
		z.zr = zr
	}
	return z.zr, nil
}

func (z *zlibStream) close() {
	if z.zr != nil {
		_ = z.zr.Close()
		z.zr = nil
	}
	z.q.buf = z.q.buf[:0]
	z.q.off = 0
}

// framebuffer maintains the server's 32bpp BGRA image and persistent decoders.
type framebuffer struct {
	width  int
	height int
	pix    []byte // width * height * 4, BGRA

	zlibDec zlibStream
	zrleDec zlibStream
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
	var hdr [12]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return false, false, nil, err
	}
	x := int(binary.BigEndian.Uint16(hdr[0:2]))
	y := int(binary.BigEndian.Uint16(hdr[2:4]))
	w := int(binary.BigEndian.Uint16(hdr[4:6]))
	h := int(binary.BigEndian.Uint16(hdr[6:8]))
	enc := int32(binary.BigEndian.Uint32(hdr[8:12]))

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
	var pos [4]byte
	if _, err := io.ReadFull(r, pos[:]); err != nil {
		return err
	}
	srcX := int(binary.BigEndian.Uint16(pos[0:2]))
	srcY := int(binary.BigEndian.Uint16(pos[2:4]))
	if w <= 0 || h <= 0 {
		return nil
	}
	stride := fb.width * 4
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
		copy(rowBuf, fb.pix[sy*stride+srcX*4:sy*stride+(srcX+w)*4])
		copy(fb.pix[ty*stride+x*4:ty*stride+(x+w)*4], rowBuf)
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
	var lb [4]byte
	if _, err := io.ReadFull(r, lb[:]); err != nil {
		return err
	}
	length := binary.BigEndian.Uint32(lb[:])
	if length == 0 {
		return nil
	}
	zr, err := fb.zlibDec.feed(r, int(length))
	if err != nil {
		return err
	}
	return fb.decodeRaw(zr, x, y, w, h)
}

// decodeZRLE decodes RFC 6143 §7.7.6 ZRLE tiles using 3-byte little-endian
// CPixels ([B, G, R]) matching our 32bpp depth-24 BGRA SetPixelFormat.
func (fb *framebuffer) decodeZRLE(r io.Reader, x, y, w, h int) error {
	var lb [4]byte
	if _, err := io.ReadFull(r, lb[:]); err != nil {
		return err
	}
	length := binary.BigEndian.Uint32(lb[:])
	if length == 0 {
		return nil
	}
	zr, err := fb.zrleDec.feed(r, int(length))
	if err != nil {
		return err
	}

	var (
		b1      [1]byte
		cpix    [3]byte
		palette [128]uint32
	)
	tile := fb.tile[:]
	rawTile := fb.rawTile[:]

	readByte := func() (byte, error) {
		_, err := io.ReadFull(zr, b1[:])
		return b1[0], err
	}
	readCPixel32 := func() (uint32, error) {
		_, err := io.ReadFull(zr, cpix[:])
		return uint32(cpix[0]) | uint32(cpix[1])<<8 | uint32(cpix[2])<<16 | 0xFF000000, err
	}
	readPalette := func(n int) error {
		buf := rawTile[:n*3]
		if _, err := io.ReadFull(zr, buf); err != nil {
			return err
		}
		for i := range n {
			o := i * 3
			palette[i] = uint32(buf[o]) | uint32(buf[o+1])<<8 | uint32(buf[o+2])<<16 | 0xFF000000
		}
		return nil
	}
	readRunLen := func() (int, error) {
		run := 1
		for {
			b, err := readByte()
			if err != nil {
				return 0, err
			}
			run += int(b)
			if b != 255 {
				return run, nil
			}
		}
	}

	stride := fb.width * 4
	for ty := 0; ty < h; ty += 64 {
		th := min(64, h-ty)
		for tx := 0; tx < w; tx += 64 {
			tw := min(64, w-tx)
			sub, err := readByte()
			if err != nil {
				return err
			}
			pixels := tw * th

			switch {
			case sub == 0: // Raw
				buf := rawTile[:pixels*3]
				if _, err := io.ReadFull(zr, buf); err != nil {
					return err
				}
				dst := tile[:pixels*4]
				if pixels > 0 {
					_ = buf[pixels*3-1]
					_ = dst[pixels*4-1]
					for i := range pixels {
						si := i * 3
						di := i * 4
						dst[di] = buf[si]
						dst[di+1] = buf[si+1]
						dst[di+2] = buf[si+2]
						dst[di+3] = 0xFF
					}
				}

			case sub == 1: // Solid
				c, err := readCPixel32()
				if err != nil {
					return err
				}
				dst := tile[:pixels*4]
				for i := 0; i < len(dst); i += 4 {
					binary.LittleEndian.PutUint32(dst[i:], c)
				}

			case sub >= 2 && sub <= 16: // Packed palette
				palSize := int(sub)
				if err := readPalette(palSize); err != nil {
					return err
				}
				bitsPerPix := 4
				mask := byte(0x0F)
				switch {
				case palSize == 2:
					bitsPerPix = 1
					mask = 0x01
				case palSize <= 4:
					bitsPerPix = 2
					mask = 0x03
				}
				rowBytes := (tw*bitsPerPix + 7) / 8
				packed := rawTile[:th*rowBytes]
				if _, err := io.ReadFull(zr, packed); err != nil {
					return err
				}
				dst := tile[:pixels*4]
				for row := range th {
					pRow := packed[row*rowBytes : (row+1)*rowBytes]
					dRow := dst[row*tw*4 : (row+1)*tw*4]
					switch bitsPerPix {
					case 4:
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
					default:
						var cur byte
						bitsLeft := 0
						pIdx := 0
						for col := range tw {
							if bitsLeft == 0 {
								cur = pRow[pIdx]
								pIdx++
								bitsLeft = 8
							}
							bitsLeft -= bitsPerPix
							idx := int((cur >> bitsLeft) & mask)
							if idx >= palSize {
								return errors.New("rfb: ZRLE palette index out of range")
							}
							binary.LittleEndian.PutUint32(dRow[col*4:], palette[idx])
						}
					}
				}

			case sub == 128: // Plain RLE
				pos := 0
				for pos < pixels {
					c, err := readCPixel32()
					if err != nil {
						return err
					}
					run, err := readRunLen()
					if err != nil {
						return err
					}
					if pos+run > pixels {
						return errors.New("rfb: ZRLE plain RLE overflow")
					}
					end := (pos + run) * 4
					for off := pos * 4; off < end; off += 4 {
						binary.LittleEndian.PutUint32(tile[off:], c)
					}
					pos += run
				}

			case sub >= 130: // Palette RLE
				palSize := int(sub - 128)
				if err := readPalette(palSize); err != nil {
					return err
				}
				pos := 0
				for pos < pixels {
					idxByte, err := readByte()
					if err != nil {
						return err
					}
					idx := int(idxByte & 0x7F)
					if idx >= palSize {
						return errors.New("rfb: ZRLE palette RLE index out of range")
					}
					run := 1
					if idxByte&0x80 != 0 {
						run, err = readRunLen()
						if err != nil {
							return err
						}
					}
					if pos+run > pixels {
						return errors.New("rfb: ZRLE palette RLE overflow")
					}
					c := palette[idx]
					end := (pos + run) * 4
					for off := pos * 4; off < end; off += 4 {
						binary.LittleEndian.PutUint32(tile[off:], c)
					}
					pos += run
				}

			default:
				return fmt.Errorf("rfb: invalid ZRLE subencoding %d", sub)
			}

			for row := range th {
				fb.blitRow(x+tx, y+ty+row, tw, tile[row*tw*4:(row+1)*tw*4], stride)
			}
		}
	}
	return nil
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
	mask := make([]byte, maskStride*h)
	if _, err := io.ReadFull(r, mask); err != nil {
		return nil, err
	}
	rgba := make([]byte, w*h*4)
	for y := range h {
		for x := range w {
			si := (y*w + x) * 4
			bit := mask[y*maskStride+x/8] & (0x80 >> (x % 8))
			if bit != 0 {
				// pix is BGRA little-endian -> RGBA straight.
				rgba[si] = pix[si+2]
				rgba[si+1] = pix[si+1]
				rgba[si+2] = pix[si]
				rgba[si+3] = 255
			}
		}
	}
	return &server.CursorShape{
		Width:  w,
		Height: h,
		HotX:   max(0, min(hotX, w-1)),
		HotY:   max(0, min(hotY, h-1)),
		Pixels: rgba,
	}, nil
}
