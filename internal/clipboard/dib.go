package clipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
)

// errDIB reports a device-independent bitmap of a kind this package does
// not read.
var errDIB = errors.New("clipboard: an unsupported bitmap")

const (
	biRGB       = 0
	biBitfields = 3
)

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
	bits := int(le.Uint16(b[14:]))
	compression := le.Uint32(b[16:])
	if size < 40 || size > len(b) || w <= 0 || h == 0 || w > 1<<15 || h > 1<<15 || h < -(1<<15) {
		return nil, errDIB
	}
	topDown := h < 0
	if topDown {
		h = -h
	}
	if (bits != 24 && bits != 32) || (compression != biRGB && compression != biBitfields) {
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
	} else if bits == 32 && size >= 56 {
		am = le.Uint32(b[52:])
	}
	if bits == 32 && compression == biRGB && am == 0 {
		am = 0xff000000 // often alpha, often zeros; checked below
	}
	stride := (w*bits/8 + 3) &^ 3
	if off+stride*h > len(b) {
		return nil, errDIB
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	anyAlpha := false
	for y := range h {
		row := b[off+stride*y:]
		dy := h - 1 - y
		if topDown {
			dy = y
		}
		for x := range w {
			var px uint32
			if bits == 32 {
				px = le.Uint32(row[x*4:])
			} else {
				px = uint32(row[x*3]) | uint32(row[x*3+1])<<8 | uint32(row[x*3+2])<<16
			}
			a := uint8(255)
			if am != 0 {
				a = channel(px, am)
				anyAlpha = anyAlpha || a != 0
			}
			i := img.PixOffset(x, dy)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = channel(px, rm), channel(px, gm), channel(px, bm), a
		}
	}
	if am != 0 && !anyAlpha {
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
	if mask == 0 {
		return 0
	}
	shift := 0
	for mask&1 == 0 {
		mask >>= 1
		shift++
	}
	v := (px >> shift) & mask
	if mask == 0xff {
		return uint8(v)
	}
	return uint8(v * 255 / mask)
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
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Rect, image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(img, img.Rect, src, r.Min, draw.Over)
	out := make([]byte, 40+w*h*4)
	le := binary.LittleEndian
	le.PutUint32(out, 40)
	le.PutUint32(out[4:], uint32(w))
	le.PutUint32(out[8:], uint32(h))
	le.PutUint16(out[12:], 1)
	le.PutUint16(out[14:], 32)
	le.PutUint32(out[20:], uint32(w*h*4))
	for y := range h {
		srcRow := img.Pix[y*img.Stride:]
		dst := out[40+(h-1-y)*w*4:]
		for x := range w {
			dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = srcRow[x*4+2], srcRow[x*4+1], srcRow[x*4], 0
		}
	}
	return out, nil
}
