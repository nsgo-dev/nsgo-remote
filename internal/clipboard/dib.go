package clipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math/bits"
	"sync"
)

type pngBufPool struct{ pool sync.Pool }

func (p *pngBufPool) Get() *png.EncoderBuffer {
	if v := p.pool.Get(); v != nil {
		return v.(*png.EncoderBuffer)
	}
	return nil
}

func (p *pngBufPool) Put(b *png.EncoderBuffer) { p.pool.Put(b) }

var clipboardPNGEncoder = png.Encoder{BufferPool: &pngBufPool{}}

// maxPooledDIBPix caps temporary NRGBA pixel buffers retained in dibPixPool.
const maxPooledDIBPix = 16 << 20

var dibPixPool = sync.Pool{
	New: func() any { return new([]byte) },
}

// errDIB reports a device-independent bitmap of a kind this package does
// not read.
var errDIB = errors.New("clipboard: an unsupported bitmap")

const (
	biRGB       = 0
	biBitfields = 3
)

type maskInfo struct {
	shift uint
	max   uint32
}

func parseMask(mask uint32) maskInfo {
	if mask == 0 {
		return maskInfo{}
	}
	s := uint(bits.TrailingZeros32(mask))
	return maskInfo{shift: s, max: mask >> s}
}

func (m maskInfo) extract(px uint32) uint8 {
	if m.max == 0 {
		return 0
	}
	v := (px >> m.shift) & m.max
	if m.max == 0xff {
		return uint8(v)
	}
	return uint8(v * 255 / m.max)
}

// dibToPNG encodes a CF_DIB or CF_DIBV5 bitmap of 24 or 32 bits a pixel as
// a PNG.
func dibToPNG(b []byte) ([]byte, error) {
	if len(b) < 40 {
		return nil, errDIB
	}
	le := binary.LittleEndian
	size := int(le.Uint32(b))
	w := int(int32(le.Uint32(b[4:])))
	h := int(int32(le.Uint32(b[8:])))
	bpp := int(le.Uint16(b[14:]))
	compression := le.Uint32(b[16:])
	if size < 40 || size > len(b) || w <= 0 || h == 0 || w > 1<<15 || h > 1<<15 || h < -(1<<15) {
		return nil, errDIB
	}
	topDown := h < 0
	if topDown {
		h = -h
	}
	if (bpp != 24 && bpp != 32) || (compression != biRGB && compression != biBitfields) {
		return nil, errDIB
	}
	// Masks of red, green, blue and alpha: in the header from a V4 one on,
	// after a plain one otherwise.
	rm, gm, bm, am := uint32(0xff0000), uint32(0xff00), uint32(0xff), uint32(0)
	off := size
	if compression == biBitfields {
		if size == 40 {
			if len(b) < 52 {
				return nil, errDIB
			}
			off += 12
		}
		rm, gm, bm = le.Uint32(b[40:]), le.Uint32(b[44:]), le.Uint32(b[48:])
		if size >= 56 {
			am = le.Uint32(b[52:])
		}
	} else if bpp == 32 && size >= 56 {
		am = le.Uint32(b[52:])
	}
	if bpp == 32 && compression == biRGB && am == 0 {
		am = 0xff000000 // often alpha, often zeros; checked below
	}
	stride := (w*bpp/8 + 3) &^ 3
	if off+stride*h > len(b) {
		return nil, errDIB
	}
	rowBytes := w * 4
	pixSize := rowBytes * h
	pixPtr := dibPixPool.Get().(*[]byte)
	pix := *pixPtr
	if cap(pix) < pixSize {
		pix = make([]byte, pixSize)
	} else {
		pix = pix[:pixSize]
	}
	defer func() {
		if cap(pix) <= maxPooledDIBPix {
			*pixPtr = pix[:0]
			dibPixPool.Put(pixPtr)
		}
	}()
	img := &image.NRGBA{Pix: pix, Stride: rowBytes, Rect: image.Rect(0, 0, w, h)}
	var alphaOr byte
	switch {
	case bpp == 32 && rm == 0xff0000 && gm == 0xff00 && bm == 0xff && am == 0xff000000:
		var alphaOr64 uint64
		for y := range h {
			row := b[off+stride*y : off+stride*y+rowBytes]
			dy := h - 1 - y
			if topDown {
				dy = y
			}
			dst := img.Pix[dy*img.Stride : dy*img.Stride+rowBytes]
			_ = row[rowBytes-1]
			_ = dst[rowBytes-1]
			i := 0
			for ; i+16 <= rowBytes; i += 16 {
				v0 := le.Uint64(row[i:])
				v1 := le.Uint64(row[i+8:])
				alphaOr64 |= v0 | v1
				le.PutUint64(dst[i:], (v0&0xFF00FF00FF00FF00)|((v0&0x000000FF000000FF)<<16)|((v0&0x00FF000000FF0000)>>16))
				le.PutUint64(dst[i+8:], (v1&0xFF00FF00FF00FF00)|((v1&0x000000FF000000FF)<<16)|((v1&0x00FF000000FF0000)>>16))
			}
			for ; i+8 <= rowBytes; i += 8 {
				v := le.Uint64(row[i:])
				alphaOr64 |= v
				le.PutUint64(dst[i:], (v&0xFF00FF00FF00FF00)|((v&0x000000FF000000FF)<<16)|((v&0x00FF000000FF0000)>>16))
			}
			for ; i < rowBytes; i += 4 {
				v := le.Uint32(row[i:])
				alphaOr |= byte(v >> 24)
				le.PutUint32(dst[i:], (v&0xFF00FF00)|((v&0x000000FF)<<16)|((v&0x00FF0000)>>16))
			}
		}
		if alphaOr64&0xFF000000FF000000 != 0 {
			alphaOr = 1
		}
	case bpp == 32 && rm == 0xff0000 && gm == 0xff00 && bm == 0xff && am == 0:
		for y := range h {
			row := b[off+stride*y : off+stride*y+rowBytes]
			dy := h - 1 - y
			if topDown {
				dy = y
			}
			dst := img.Pix[dy*img.Stride : dy*img.Stride+rowBytes]
			_ = row[rowBytes-1]
			_ = dst[rowBytes-1]
			i := 0
			for ; i+16 <= rowBytes; i += 16 {
				v0 := le.Uint64(row[i:])
				v1 := le.Uint64(row[i+8:])
				le.PutUint64(dst[i:], (v0&0x0000FF000000FF00)|((v0&0x000000FF000000FF)<<16)|((v0&0x00FF000000FF0000)>>16)|0xFF000000FF000000)
				le.PutUint64(dst[i+8:], (v1&0x0000FF000000FF00)|((v1&0x000000FF000000FF)<<16)|((v1&0x00FF000000FF0000)>>16)|0xFF000000FF000000)
			}
			for ; i+8 <= rowBytes; i += 8 {
				v := le.Uint64(row[i:])
				le.PutUint64(dst[i:], (v&0x0000FF000000FF00)|((v&0x000000FF000000FF)<<16)|((v&0x00FF000000FF0000)>>16)|0xFF000000FF000000)
			}
			for ; i < rowBytes; i += 4 {
				v := le.Uint32(row[i:])
				le.PutUint32(dst[i:], (v&0x0000FF00)|((v&0x000000FF)<<16)|((v&0x00FF0000)>>16)|0xFF000000)
			}
		}
	case bpp == 24 && rm == 0xff0000 && gm == 0xff00 && bm == 0xff && am == 0:
		for y := range h {
			row := b[off+stride*y : off+stride*y+w*3]
			dy := h - 1 - y
			if topDown {
				dy = y
			}
			dst := img.Pix[dy*img.Stride : dy*img.Stride+rowBytes]
			_ = row[w*3-1]
			_ = dst[rowBytes-1]
			x := 0
			for ; x+2 <= w; x += 2 {
				si, di := x*3, x*4
				p0 := uint32(row[si+2]) | uint32(row[si+1])<<8 | uint32(row[si])<<16 | 0xFF000000
				p1 := uint32(row[si+5]) | uint32(row[si+4])<<8 | uint32(row[si+3])<<16 | 0xFF000000
				le.PutUint64(dst[di:], uint64(p0)|uint64(p1)<<32)
			}
			if x < w {
				si, di := x*3, x*4
				le.PutUint32(dst[di:], uint32(row[si+2])|uint32(row[si+1])<<8|uint32(row[si])<<16|0xFF000000)
			}
		}
	default:
		ri, gi, bi, ai := parseMask(rm), parseMask(gm), parseMask(bm), parseMask(am)
		for y := range h {
			row := b[off+stride*y:]
			dy := h - 1 - y
			if topDown {
				dy = y
			}
			dst := img.Pix[dy*img.Stride : dy*img.Stride+rowBytes]
			_ = dst[rowBytes-1]
			for x := range w {
				var px uint32
				if bpp == 32 {
					px = le.Uint32(row[x*4:])
				} else {
					px = uint32(row[x*3]) | uint32(row[x*3+1])<<8 | uint32(row[x*3+2])<<16
				}
				a := uint8(255)
				if am != 0 {
					a = ai.extract(px)
					alphaOr |= a
				}
				di := x * 4
				dst[di], dst[di+1], dst[di+2], dst[di+3] = ri.extract(px), gi.extract(px), bi.extract(px), a
			}
		}
	}
	if am != 0 && alphaOr == 0 {
		// A bitmap whose alpha is all zeros has none.
		pix := img.Pix
		i := 0
		for ; i+8 <= len(pix); i += 8 {
			le.PutUint64(pix[i:], le.Uint64(pix[i:])|0xFF000000FF000000)
		}
		for ; i+4 <= len(pix); i += 4 {
			pix[i+3] = 255
		}
	}
	var out bytes.Buffer
	out.Grow(max(4096, pixSize/4))
	if err := clipboardPNGEncoder.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// channel reads the bits of mask from px, scaled to eight.
func channel(px, mask uint32) uint8 {
	return parseMask(mask).extract(px)
}

// pngToDIB decodes a PNG into a CF_DIB bitmap of 32 bits a pixel, bottom up,
// over white, which apps that read no PNG paste.
func pngToDIB(data []byte) ([]byte, error) {
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	r := src.Bounds()
	w, h := r.Dx(), r.Dy()
	out := make([]byte, 40+w*h*4)
	le := binary.LittleEndian
	le.PutUint32(out, 40)
	le.PutUint32(out[4:], uint32(w))
	le.PutUint32(out[8:], uint32(h))
	le.PutUint16(out[12:], 1)
	le.PutUint16(out[14:], 32)
	le.PutUint32(out[20:], uint32(w*h*4))
	if w == 0 || h == 0 {
		return out, nil
	}
	rowBytes := w * 4
	switch s := src.(type) {
	case *image.NRGBA:
		const div255Recip = uint64(0x80808081)
		for y := range h {
			sOff := (r.Min.Y+y-s.Rect.Min.Y)*s.Stride + (r.Min.X-s.Rect.Min.X)*4
			srcRow := s.Pix[sOff : sOff+rowBytes]
			dst := out[40+(h-1-y)*rowBytes : 40+(h-y)*rowBytes]
			_ = srcRow[rowBytes-1]
			_ = dst[rowBytes-1]
			i := 0
			for ; i+8 <= rowBytes; i += 8 {
				v := le.Uint64(srcRow[i:])
				am := v & 0xFF000000FF000000
				if am == 0xFF000000FF000000 {
					le.PutUint64(dst[i:], (v&0x0000FF000000FF00)|((v&0x000000FF000000FF)<<16)|((v&0x00FF000000FF0000)>>16))
					continue
				}
				if am == 0 {
					le.PutUint64(dst[i:], 0x00FFFFFF00FFFFFF)
					continue
				}
				for j := range 2 {
					p := uint32(v >> (j * 32))
					o := i + j*4
					switch a := p >> 24; a {
					case 255:
						le.PutUint32(dst[o:], (p&0x0000FF00)|((p&0x000000FF)<<16)|((p&0x00FF0000)>>16))
					case 0:
						le.PutUint32(dst[o:], 0x00FFFFFF)
					default:
						inv := (255 - a) * 257
						mul := uint64(a*257) * div255Recip
						rr := (inv + uint32((uint64(p&0xFF)*mul)>>39)) >> 8
						gg := (inv + uint32((uint64((p>>8)&0xFF)*mul)>>39)) >> 8
						bb := (inv + uint32((uint64((p>>16)&0xFF)*mul)>>39)) >> 8
						le.PutUint32(dst[o:], bb|gg<<8|rr<<16)
					}
				}
			}
			for ; i < rowBytes; i += 4 {
				p := le.Uint32(srcRow[i:])
				switch a := p >> 24; a {
				case 255:
					le.PutUint32(dst[i:], (p&0x0000FF00)|((p&0x000000FF)<<16)|((p&0x00FF0000)>>16))
				case 0:
					le.PutUint32(dst[i:], 0x00FFFFFF)
				default:
					inv := (255 - a) * 257
					mul := uint64(a*257) * div255Recip
					rr := (inv + uint32((uint64(p&0xFF)*mul)>>39)) >> 8
					gg := (inv + uint32((uint64((p>>8)&0xFF)*mul)>>39)) >> 8
					bb := (inv + uint32((uint64((p>>16)&0xFF)*mul)>>39)) >> 8
					le.PutUint32(dst[i:], bb|gg<<8|rr<<16)
				}
			}
		}
		return out, nil

	case *image.RGBA:
		for y := range h {
			sOff := (r.Min.Y+y-s.Rect.Min.Y)*s.Stride + (r.Min.X-s.Rect.Min.X)*4
			srcRow := s.Pix[sOff : sOff+rowBytes]
			dst := out[40+(h-1-y)*rowBytes : 40+(h-y)*rowBytes]
			_ = srcRow[rowBytes-1]
			_ = dst[rowBytes-1]
			i := 0
			for ; i+8 <= rowBytes; i += 8 {
				v := le.Uint64(srcRow[i:])
				am := v & 0xFF000000FF000000
				if am == 0xFF000000FF000000 {
					le.PutUint64(dst[i:], (v&0x0000FF000000FF00)|((v&0x000000FF000000FF)<<16)|((v&0x00FF000000FF0000)>>16))
					continue
				}
				if am == 0 {
					le.PutUint64(dst[i:], 0x00FFFFFF00FFFFFF)
					continue
				}
				for j := range 2 {
					p := uint32(v >> (j * 32))
					o := i + j*4
					switch a := p >> 24; a {
					case 255:
						le.PutUint32(dst[o:], (p&0x0000FF00)|((p&0x000000FF)<<16)|((p&0x00FF0000)>>16))
					case 0:
						le.PutUint32(dst[o:], 0x00FFFFFF)
					default:
						inv := 255 - a
						rr := min((p&0xFF)+inv, 255)
						gg := min(((p>>8)&0xFF)+inv, 255)
						bb := min(((p>>16)&0xFF)+inv, 255)
						le.PutUint32(dst[o:], bb|gg<<8|rr<<16)
					}
				}
			}
			for ; i < rowBytes; i += 4 {
				p := le.Uint32(srcRow[i:])
				switch a := p >> 24; a {
				case 255:
					le.PutUint32(dst[i:], (p&0x0000FF00)|((p&0x000000FF)<<16)|((p&0x00FF0000)>>16))
				case 0:
					le.PutUint32(dst[i:], 0x00FFFFFF)
				default:
					inv := 255 - a
					rr := min((p&0xFF)+inv, 255)
					gg := min(((p>>8)&0xFF)+inv, 255)
					bb := min(((p>>16)&0xFF)+inv, 255)
					le.PutUint32(dst[i:], bb|gg<<8|rr<<16)
				}
			}
		}
		return out, nil
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Rect, image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(img, img.Rect, src, r.Min, draw.Over)
	for y := range h {
		srcRow := img.Pix[y*img.Stride : y*img.Stride+rowBytes]
		dst := out[40+(h-1-y)*rowBytes : 40+(h-y)*rowBytes]
		_ = srcRow[rowBytes-1]
		_ = dst[rowBytes-1]
		for i := 0; i < rowBytes; i += 4 {
			v := le.Uint32(srcRow[i:])
			le.PutUint32(dst[i:], (v&0x0000FF00)|((v&0x000000FF)<<16)|((v&0x00FF0000)>>16))
		}
	}
	return out, nil
}
