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
)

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
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	var alphaOr byte
	rowBytes := w * 4
	switch {
	case bpp == 32 && rm == 0xff0000 && gm == 0xff00 && bm == 0xff && am == 0xff000000:
		for y := range h {
			row := b[off+stride*y : off+stride*y+rowBytes]
			dy := h - 1 - y
			if topDown {
				dy = y
			}
			dst := img.Pix[dy*img.Stride : dy*img.Stride+rowBytes]
			_ = row[rowBytes-1]
			_ = dst[rowBytes-1]
			for i := 0; i < rowBytes; i += 4 {
				v := le.Uint32(row[i:])
				alphaOr |= byte(v >> 24)
				le.PutUint32(dst[i:], (v&0xFF00FF00)|((v&0x000000FF)<<16)|((v&0x00FF0000)>>16))
			}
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
			for i := 0; i < rowBytes; i += 4 {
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
			for x := range w {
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
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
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
		for y := range h {
			sOff := (r.Min.Y+y-s.Rect.Min.Y)*s.Stride + (r.Min.X-s.Rect.Min.X)*4
			srcRow := s.Pix[sOff : sOff+rowBytes]
			dst := out[40+(h-1-y)*rowBytes : 40+(h-y)*rowBytes]
			_ = srcRow[rowBytes-1]
			_ = dst[rowBytes-1]
			for i := 0; i < rowBytes; i += 4 {
				a := uint32(srcRow[i+3])
				switch a {
				case 255:
					v := le.Uint32(srcRow[i:])
					le.PutUint32(dst[i:], (v&0x0000FF00)|((v&0x000000FF)<<16)|((v&0x00FF0000)>>16))
				case 0:
					le.PutUint32(dst[i:], 0x00FFFFFF)
				default:
					inv := (255 - a) * 257
					rr := (inv + (uint32(srcRow[i])*257*a)/255) >> 8
					gg := (inv + (uint32(srcRow[i+1])*257*a)/255) >> 8
					bb := (inv + (uint32(srcRow[i+2])*257*a)/255) >> 8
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
			for i := 0; i < rowBytes; i += 4 {
				a := uint32(srcRow[i+3])
				switch a {
				case 255:
					v := le.Uint32(srcRow[i:])
					le.PutUint32(dst[i:], (v&0x0000FF00)|((v&0x000000FF)<<16)|((v&0x00FF0000)>>16))
				case 0:
					le.PutUint32(dst[i:], 0x00FFFFFF)
				default:
					inv := 255 - a
					rr := min(uint32(srcRow[i])+inv, 255)
					gg := min(uint32(srcRow[i+1])+inv, 255)
					bb := min(uint32(srcRow[i+2])+inv, 255)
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
