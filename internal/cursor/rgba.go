package cursor

// straightRGBA returns rows of premultiplied 4-byte pixels, in B, G, R, A
// order when bgra and R, G, B, A otherwise, as straight RGBA, and whether
// any pixel shows. Without alpha every pixel is opaque.
func straightRGBA(data []byte, width, height, stride int, bgra, alpha bool) ([]byte, bool) {
	out := make([]byte, width*height*4)
	opaque := false
	for y := range height {
		row := data[y*stride : y*stride+width*4]
		dst := out[y*width*4 : (y+1)*width*4]
		for i := 0; i < len(row); i += 4 {
			r, g, b, a := row[i], row[i+1], row[i+2], row[i+3]
			if bgra {
				r, b = b, r
			}
			if !alpha {
				a = 255
			}
			if a != 0 {
				opaque = true
			}
			if a != 0 && a != 255 {
				r, g, b = unpremultiply(r, a), unpremultiply(g, a), unpremultiply(b, a)
			}
			dst[i], dst[i+1], dst[i+2], dst[i+3] = r, g, b, a
		}
	}
	return out, opaque
}

func unpremultiply(c, a byte) byte {
	return byte(min(255, (int(c)*255+int(a)/2)/int(a)))
}

// Painted is a picture of the screen with the cursor painted in, and one
// of the same moment without it, in the same 4-byte format, rows stride
// bytes apart.
type painted struct {
	with, without         []byte
	width, height, stride int
	bgra, yInvert         bool
}

// cursorAt returns the cursor's straight RGBA image in the box of width ×
// height pixels at x, y of the screen: the pixels the painted cursor
// changed, opaque, and the rest clear; and whether any changed.
func (p painted) cursorAt(x, y, width, height int) ([]byte, bool) {
	out := make([]byte, width*height*4)
	shows := false
	for by := range height {
		sy := y + by
		if sy < 0 || sy >= p.height {
			continue
		}
		if p.yInvert {
			sy = p.height - 1 - sy
		}
		for bx := range width {
			sx := x + bx
			if sx < 0 || sx >= p.width {
				continue
			}
			i := sy*p.stride + sx*4
			a, b := p.with[i:i+3], p.without[i:i+3]
			if a[0] == b[0] && a[1] == b[1] && a[2] == b[2] {
				continue
			}
			o := (by*width + bx) * 4
			copy(out[o:o+3], a)
			if p.bgra {
				out[o], out[o+2] = out[o+2], out[o]
			}
			out[o+3] = 255
			shows = true
		}
	}
	return out, shows
}
