package cursor

// StraightRGBA returns rows of premultiplied 4-byte pixels, in B, G, R, A
// order when bgra and R, G, B, A otherwise, as straight RGBA, and whether
// any pixel shows. Without alpha every pixel is opaque.
func StraightRGBA(data []byte, width, height, stride int, bgra, alpha bool) ([]byte, bool) {
	out := make([]byte, width*height*4)
	if width <= 0 || height <= 0 {
		return out, false
	}
	rowBytes := width * 4
	if !alpha {
		for y := range height {
			row := data[y*stride : y*stride+rowBytes]
			dst := out[y*rowBytes : (y+1)*rowBytes]
			_ = row[rowBytes-1]
			_ = dst[rowBytes-1]
			if bgra {
				for i := 0; i < rowBytes; i += 4 {
					dst[i], dst[i+1], dst[i+2], dst[i+3] = row[i+2], row[i+1], row[i], 255
				}
			} else {
				for i := 0; i < rowBytes; i += 4 {
					dst[i], dst[i+1], dst[i+2], dst[i+3] = row[i], row[i+1], row[i+2], 255
				}
			}
		}
		return out, true
	}
	opaque := false
	if bgra {
		for y := range height {
			row := data[y*stride : y*stride+rowBytes]
			dst := out[y*rowBytes : (y+1)*rowBytes]
			_ = row[rowBytes-1]
			_ = dst[rowBytes-1]
			for i := 0; i < rowBytes; i += 4 {
				a := row[i+3]
				if a == 0 {
					continue // out is already zero-initialized
				}
				opaque = true
				if a == 255 {
					dst[i], dst[i+1], dst[i+2], dst[i+3] = row[i+2], row[i+1], row[i], 255
					continue
				}
				dst[i] = unpremultiply(row[i+2], a)
				dst[i+1] = unpremultiply(row[i+1], a)
				dst[i+2] = unpremultiply(row[i], a)
				dst[i+3] = a
			}
		}
		return out, opaque
	}
	for y := range height {
		row := data[y*stride : y*stride+rowBytes]
		dst := out[y*rowBytes : (y+1)*rowBytes]
		_ = row[rowBytes-1]
		_ = dst[rowBytes-1]
		for i := 0; i < rowBytes; i += 4 {
			a := row[i+3]
			if a == 0 {
				continue
			}
			opaque = true
			if a == 255 {
				dst[i], dst[i+1], dst[i+2], dst[i+3] = row[i], row[i+1], row[i+2], 255
				continue
			}
			dst[i] = unpremultiply(row[i], a)
			dst[i+1] = unpremultiply(row[i+1], a)
			dst[i+2] = unpremultiply(row[i+2], a)
			dst[i+3] = a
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
	byStart := max(0, -y)
	byEnd := min(height, p.height-y)
	bxStart := max(0, -x)
	bxEnd := min(width, p.width-x)
	if byStart >= byEnd || bxStart >= bxEnd {
		return out, false
	}
	shows := false
	span := (bxEnd - bxStart) * 4
	for by := byStart; by < byEnd; by++ {
		sy := y + by
		if p.yInvert {
			sy = p.height - 1 - sy
		}
		srcBase := sy*p.stride + (x+bxStart)*4
		wRow := p.with[srcBase : srcBase+span]
		woRow := p.without[srcBase : srcBase+span]
		dstBase := (by*width + bxStart) * 4
		oRow := out[dstBase : dstBase+span]
		_ = wRow[span-1]
		_ = woRow[span-1]
		_ = oRow[span-1]
		if p.bgra {
			for i := 0; i < span; i += 4 {
				c0, c1, c2 := wRow[i], wRow[i+1], wRow[i+2]
				if c0 == woRow[i] && c1 == woRow[i+1] && c2 == woRow[i+2] {
					continue
				}
				oRow[i], oRow[i+1], oRow[i+2], oRow[i+3] = c2, c1, c0, 255
				shows = true
			}
		} else {
			for i := 0; i < span; i += 4 {
				c0, c1, c2 := wRow[i], wRow[i+1], wRow[i+2]
				if c0 == woRow[i] && c1 == woRow[i+1] && c2 == woRow[i+2] {
					continue
				}
				oRow[i], oRow[i+1], oRow[i+2], oRow[i+3] = c0, c1, c2, 255
				shows = true
			}
		}
	}
	return out, shows
}
