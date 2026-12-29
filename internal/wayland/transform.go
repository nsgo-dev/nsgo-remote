//go:build linux

package wayland

import "encoding/binary"

// Unturned returns the pixel of an output's own width × height picture that
// its transform, one of wl_output's, shows at x, y of the upright one.
func Unturned(transform int32, x, y, width, height int) (int, int) {
	switch transform {
	case 1: // 90
		return y, height - 1 - x
	case 2: // 180
		return width - 1 - x, height - 1 - y
	case 3: // 270
		return width - 1 - y, x
	case 4: // flipped
		return width - 1 - x, y
	case 5: // flipped 90
		return y, x
	case 6: // flipped 180
		return x, height - 1 - y
	case 7: // flipped 270
		return width - 1 - y, height - 1 - x
	}
	return x, y
}

// turnBlock is the side of the squares Upright copies, whose rows and columns
// both fit the processor's nearest cache.
const turnBlock = 32

// Upright copies b's picture, of an output with transform, into dst as the
// user sees it, in packed rows of width pixels. dst grows as it needs to.
func (b *Buffer) Upright(dst []byte, transform int32) (out []byte, width, height int) {
	width, height = b.Width, b.Height
	if transform%2 != 0 {
		width, height = height, width
	}
	if n := width * height * 4; cap(dst) < n {
		dst = make([]byte, n)
	} else {
		dst = dst[:n]
	}
	rowBytes := width * 4
	if width == 0 || height == 0 {
		return dst, width, height
	}
	switch transform {
	case 0: // normal
		if b.Stride == rowBytes {
			copy(dst, b.Data[:height*rowBytes])
		} else {
			for y := range height {
				copy(dst[y*rowBytes:(y+1)*rowBytes], b.Data[y*b.Stride:y*b.Stride+rowBytes])
			}
		}
		return dst, width, height
	case 6: // flipped 180 (vertical flip)
		for y := range height {
			sy := height - 1 - y
			copy(dst[y*rowBytes:(y+1)*rowBytes], b.Data[sy*b.Stride:sy*b.Stride+rowBytes])
		}
		return dst, width, height
	case 2, 4: // 180 or horizontal flip (reverse each row)
		for y := range height {
			sy := y
			if transform == 2 {
				sy = height - 1 - y
			}
			srcRow := b.Data[sy*b.Stride : sy*b.Stride+rowBytes]
			dstRow := dst[y*rowBytes : (y+1)*rowBytes]
			_ = srcRow[rowBytes-1]
			_ = dstRow[rowBytes-1]
			di := 0
			si := rowBytes - 8
			for ; si >= 0; si, di = si-8, di+8 {
				v := binary.LittleEndian.Uint64(srcRow[si:])
				binary.LittleEndian.PutUint64(dstRow[di:], (v>>32)|(v<<32))
			}
			if di+4 <= rowBytes {
				binary.LittleEndian.PutUint32(dstRow[di:], binary.LittleEndian.Uint32(srcRow[0:]))
			}
		}
		return dst, width, height
	}
	// The source steps the same way for each pixel along a row.
	x0, y0 := Unturned(transform, 0, 0, b.Width, b.Height)
	x1, y1 := Unturned(transform, 1, 0, b.Width, b.Height)
	step := (y1-y0)*b.Stride + (x1-x0)*4
	src := b.Data
	for top := 0; top < height; top += turnBlock {
		bottom := min(top+turnBlock, height)
		for left := 0; left < width; left += turnBlock {
			right := min(left+turnBlock, width)
			for y := top; y < bottom; y++ {
				sx, sy := Unturned(transform, left, y, b.Width, b.Height)
				from := sy*b.Stride + sx*4
				row := dst[(y*width+left)*4 : (y*width+right)*4]
				i := 0
				for ; i+16 <= len(row); i += 16 {
					p0 := binary.LittleEndian.Uint32(src[from:])
					p1 := binary.LittleEndian.Uint32(src[from+step:])
					p2 := binary.LittleEndian.Uint32(src[from+step*2:])
					p3 := binary.LittleEndian.Uint32(src[from+step*3:])
					from += step * 4
					binary.LittleEndian.PutUint64(row[i:], uint64(p0)|uint64(p1)<<32)
					binary.LittleEndian.PutUint64(row[i+8:], uint64(p2)|uint64(p3)<<32)
				}
				for ; i+4 <= len(row); i += 4 {
					binary.LittleEndian.PutUint32(row[i:], binary.LittleEndian.Uint32(src[from:]))
					from += step
				}
			}
		}
	}
	return dst, width, height
}

// ScreencopyTransform returns the transform a picture wlr-screencopy copied
// into b, of the output Output bound, has yet to be turned by: the output's,
// unless the compositor has turned the picture already, as Hyprland does.
func (c *Conn) ScreencopyTransform(output uint32, b *Buffer) int32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.outputs[output]
	if o == nil || c.turns || o.transform%2 != 0 && (b.Width != o.width || b.Height != o.height) {
		return 0
	}
	return o.transform
}

// outputState is what ScreencopyTransform needs of an output.
type outputState struct {
	transform     int32
	width, height int
}
