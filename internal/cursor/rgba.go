package cursor

import "encoding/binary"

var (
	// Fixed-point 32-bit reciprocal tables matching (c*255 + a/2) / a
	// bit-for-bit for all c in [0..255] and a in [1..254].
	unpremulMul [256]uint64
	unpremulAdd [256]uint64
)

func init() {
	for a := uint64(1); a < 256; a++ {
		unpremulMul[a] = ((255 << 32) + a - 1) / a
		unpremulAdd[a] = (((a / 2) << 32) + a - 1) / a
	}
}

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
			i := 0
			if bgra {
				for ; i+8 <= rowBytes; i += 8 {
					v := binary.LittleEndian.Uint64(row[i:])
					binary.LittleEndian.PutUint64(dst[i:], (v&0x0000FF000000FF00)|((v&0x000000FF000000FF)<<16)|((v&0x00FF000000FF0000)>>16)|0xFF000000FF000000)
				}
				for ; i < rowBytes; i += 4 {
					v := binary.LittleEndian.Uint32(row[i:])
					binary.LittleEndian.PutUint32(dst[i:], (v&0x0000FF00)|((v&0x000000FF)<<16)|((v&0x00FF0000)>>16)|0xFF000000)
				}
			} else {
				for ; i+8 <= rowBytes; i += 8 {
					binary.LittleEndian.PutUint64(dst[i:], binary.LittleEndian.Uint64(row[i:])|0xFF000000FF000000)
				}
				for ; i < rowBytes; i += 4 {
					binary.LittleEndian.PutUint32(dst[i:], binary.LittleEndian.Uint32(row[i:])|0xFF000000)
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
			i := 0
			for ; i+16 <= rowBytes; i += 16 {
				v0 := binary.LittleEndian.Uint64(row[i:])
				v1 := binary.LittleEndian.Uint64(row[i+8:])
				if (v0|v1)&0xFF000000FF000000 == 0 {
					continue
				}
				opaque = true
				if (v0&v1)&0xFF000000FF000000 == 0xFF000000FF000000 {
					binary.LittleEndian.PutUint64(dst[i:], (v0&0xFF00FF00FF00FF00)|((v0&0x000000FF000000FF)<<16)|((v0&0x00FF000000FF0000)>>16))
					binary.LittleEndian.PutUint64(dst[i+8:], (v1&0xFF00FF00FF00FF00)|((v1&0x000000FF000000FF)<<16)|((v1&0x00FF000000FF0000)>>16))
					continue
				}
				if am0 := v0 & 0xFF000000FF000000; am0 == 0xFF000000FF000000 {
					binary.LittleEndian.PutUint64(dst[i:], (v0&0xFF00FF00FF00FF00)|((v0&0x000000FF000000FF)<<16)|((v0&0x00FF000000FF0000)>>16))
				} else if am0 != 0 {
					if a0 := byte(v0 >> 24); a0 == 255 {
						p0 := uint32(v0)
						binary.LittleEndian.PutUint32(dst[i:], (p0&0xFF00FF00)|((p0&0x000000FF)<<16)|((p0&0x00FF0000)>>16))
					} else if a0 != 0 {
						mul, add := unpremulMul[a0], unpremulAdd[a0]
						dst[i] = unpremulFast(byte(v0>>16), mul, add)
						dst[i+1] = unpremulFast(byte(v0>>8), mul, add)
						dst[i+2] = unpremulFast(byte(v0), mul, add)
						dst[i+3] = a0
					}
					if a1 := byte(v0 >> 56); a1 == 255 {
						p1 := uint32(v0 >> 32)
						binary.LittleEndian.PutUint32(dst[i+4:], (p1&0xFF00FF00)|((p1&0x000000FF)<<16)|((p1&0x00FF0000)>>16))
					} else if a1 != 0 {
						mul, add := unpremulMul[a1], unpremulAdd[a1]
						dst[i+4] = unpremulFast(byte(v0>>48), mul, add)
						dst[i+5] = unpremulFast(byte(v0>>40), mul, add)
						dst[i+6] = unpremulFast(byte(v0>>32), mul, add)
						dst[i+7] = a1
					}
				}
				if am1 := v1 & 0xFF000000FF000000; am1 == 0xFF000000FF000000 {
					binary.LittleEndian.PutUint64(dst[i+8:], (v1&0xFF00FF00FF00FF00)|((v1&0x000000FF000000FF)<<16)|((v1&0x00FF000000FF0000)>>16))
				} else if am1 != 0 {
					if a2 := byte(v1 >> 24); a2 == 255 {
						p2 := uint32(v1)
						binary.LittleEndian.PutUint32(dst[i+8:], (p2&0xFF00FF00)|((p2&0x000000FF)<<16)|((p2&0x00FF0000)>>16))
					} else if a2 != 0 {
						mul, add := unpremulMul[a2], unpremulAdd[a2]
						dst[i+8] = unpremulFast(byte(v1>>16), mul, add)
						dst[i+9] = unpremulFast(byte(v1>>8), mul, add)
						dst[i+10] = unpremulFast(byte(v1), mul, add)
						dst[i+11] = a2
					}
					if a3 := byte(v1 >> 56); a3 == 255 {
						p3 := uint32(v1 >> 32)
						binary.LittleEndian.PutUint32(dst[i+12:], (p3&0xFF00FF00)|((p3&0x000000FF)<<16)|((p3&0x00FF0000)>>16))
					} else if a3 != 0 {
						mul, add := unpremulMul[a3], unpremulAdd[a3]
						dst[i+12] = unpremulFast(byte(v1>>48), mul, add)
						dst[i+13] = unpremulFast(byte(v1>>40), mul, add)
						dst[i+14] = unpremulFast(byte(v1>>32), mul, add)
						dst[i+15] = a3
					}
				}
			}
			for ; i+8 <= rowBytes; i += 8 {
				v := binary.LittleEndian.Uint64(row[i:])
				am := v & 0xFF000000FF000000
				if am == 0 {
					continue
				}
				opaque = true
				if am == 0xFF000000FF000000 {
					binary.LittleEndian.PutUint64(dst[i:], (v&0xFF00FF00FF00FF00)|((v&0x000000FF000000FF)<<16)|((v&0x00FF000000FF0000)>>16))
					continue
				}
				if a0 := byte(v >> 24); a0 == 255 {
					p0 := uint32(v)
					binary.LittleEndian.PutUint32(dst[i:], (p0&0xFF00FF00)|((p0&0x000000FF)<<16)|((p0&0x00FF0000)>>16))
				} else if a0 != 0 {
					mul, add := unpremulMul[a0], unpremulAdd[a0]
					dst[i] = unpremulFast(byte(v>>16), mul, add)
					dst[i+1] = unpremulFast(byte(v>>8), mul, add)
					dst[i+2] = unpremulFast(byte(v), mul, add)
					dst[i+3] = a0
				}
				if a1 := byte(v >> 56); a1 == 255 {
					p1 := uint32(v >> 32)
					binary.LittleEndian.PutUint32(dst[i+4:], (p1&0xFF00FF00)|((p1&0x000000FF)<<16)|((p1&0x00FF0000)>>16))
				} else if a1 != 0 {
					mul, add := unpremulMul[a1], unpremulAdd[a1]
					dst[i+4] = unpremulFast(byte(v>>48), mul, add)
					dst[i+5] = unpremulFast(byte(v>>40), mul, add)
					dst[i+6] = unpremulFast(byte(v>>32), mul, add)
					dst[i+7] = a1
				}
			}
			for ; i < rowBytes; i += 4 {
				a := row[i+3]
				if a == 0 {
					continue
				}
				opaque = true
				if a == 255 {
					dst[i], dst[i+1], dst[i+2], dst[i+3] = row[i+2], row[i+1], row[i], 255
					continue
				}
				mul, add := unpremulMul[a], unpremulAdd[a]
				dst[i] = unpremulFast(row[i+2], mul, add)
				dst[i+1] = unpremulFast(row[i+1], mul, add)
				dst[i+2] = unpremulFast(row[i], mul, add)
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
		i := 0
		for ; i+16 <= rowBytes; i += 16 {
			v0 := binary.LittleEndian.Uint64(row[i:])
			v1 := binary.LittleEndian.Uint64(row[i+8:])
			if (v0|v1)&0xFF000000FF000000 == 0 {
				continue
			}
			opaque = true
			if (v0&v1)&0xFF000000FF000000 == 0xFF000000FF000000 {
				binary.LittleEndian.PutUint64(dst[i:], v0)
				binary.LittleEndian.PutUint64(dst[i+8:], v1)
				continue
			}
			if am0 := v0 & 0xFF000000FF000000; am0 == 0xFF000000FF000000 {
				binary.LittleEndian.PutUint64(dst[i:], v0)
			} else if am0 != 0 {
				if a0 := byte(v0 >> 24); a0 == 255 {
					binary.LittleEndian.PutUint32(dst[i:], uint32(v0))
				} else if a0 != 0 {
					mul, add := unpremulMul[a0], unpremulAdd[a0]
					dst[i] = unpremulFast(byte(v0), mul, add)
					dst[i+1] = unpremulFast(byte(v0>>8), mul, add)
					dst[i+2] = unpremulFast(byte(v0>>16), mul, add)
					dst[i+3] = a0
				}
				if a1 := byte(v0 >> 56); a1 == 255 {
					binary.LittleEndian.PutUint32(dst[i+4:], uint32(v0>>32))
				} else if a1 != 0 {
					mul, add := unpremulMul[a1], unpremulAdd[a1]
					dst[i+4] = unpremulFast(byte(v0>>32), mul, add)
					dst[i+5] = unpremulFast(byte(v0>>40), mul, add)
					dst[i+6] = unpremulFast(byte(v0>>48), mul, add)
					dst[i+7] = a1
				}
			}
			if am1 := v1 & 0xFF000000FF000000; am1 == 0xFF000000FF000000 {
				binary.LittleEndian.PutUint64(dst[i+8:], v1)
			} else if am1 != 0 {
				if a2 := byte(v1 >> 24); a2 == 255 {
					binary.LittleEndian.PutUint32(dst[i+8:], uint32(v1))
				} else if a2 != 0 {
					mul, add := unpremulMul[a2], unpremulAdd[a2]
					dst[i+8] = unpremulFast(byte(v1), mul, add)
					dst[i+9] = unpremulFast(byte(v1>>8), mul, add)
					dst[i+10] = unpremulFast(byte(v1>>16), mul, add)
					dst[i+11] = a2
				}
				if a3 := byte(v1 >> 56); a3 == 255 {
					binary.LittleEndian.PutUint32(dst[i+12:], uint32(v1>>32))
				} else if a3 != 0 {
					mul, add := unpremulMul[a3], unpremulAdd[a3]
					dst[i+12] = unpremulFast(byte(v1>>32), mul, add)
					dst[i+13] = unpremulFast(byte(v1>>40), mul, add)
					dst[i+14] = unpremulFast(byte(v1>>48), mul, add)
					dst[i+15] = a3
				}
			}
		}
		for ; i+8 <= rowBytes; i += 8 {
			v := binary.LittleEndian.Uint64(row[i:])
			am := v & 0xFF000000FF000000
			if am == 0 {
				continue
			}
			opaque = true
			if am == 0xFF000000FF000000 {
				binary.LittleEndian.PutUint64(dst[i:], v)
				continue
			}
			if a0 := byte(v >> 24); a0 == 255 {
				binary.LittleEndian.PutUint32(dst[i:], uint32(v))
			} else if a0 != 0 {
				mul, add := unpremulMul[a0], unpremulAdd[a0]
				dst[i] = unpremulFast(byte(v), mul, add)
				dst[i+1] = unpremulFast(byte(v>>8), mul, add)
				dst[i+2] = unpremulFast(byte(v>>16), mul, add)
				dst[i+3] = a0
			}
			if a1 := byte(v >> 56); a1 == 255 {
				binary.LittleEndian.PutUint32(dst[i+4:], uint32(v>>32))
			} else if a1 != 0 {
				mul, add := unpremulMul[a1], unpremulAdd[a1]
				dst[i+4] = unpremulFast(byte(v>>32), mul, add)
				dst[i+5] = unpremulFast(byte(v>>40), mul, add)
				dst[i+6] = unpremulFast(byte(v>>48), mul, add)
				dst[i+7] = a1
			}
		}
		for ; i < rowBytes; i += 4 {
			a := row[i+3]
			if a == 0 {
				continue
			}
			opaque = true
			if a == 255 {
				binary.LittleEndian.PutUint32(dst[i:], binary.LittleEndian.Uint32(row[i:]))
				continue
			}
			mul, add := unpremulMul[a], unpremulAdd[a]
			dst[i] = unpremulFast(row[i], mul, add)
			dst[i+1] = unpremulFast(row[i+1], mul, add)
			dst[i+2] = unpremulFast(row[i+2], mul, add)
			dst[i+3] = a
		}
	}
	return out, opaque
}

func unpremulFast(c byte, mul, add uint64) byte {
	v := (uint64(c)*mul + add) >> 32
	if v > 255 {
		return 255
	}
	return byte(v)
}

func unpremultiply(c, a byte) byte {
	return unpremulFast(c, unpremulMul[a], unpremulAdd[a])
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
		i := 0
		if p.bgra {
			for ; i+16 <= span; i += 16 {
				w0 := binary.LittleEndian.Uint64(wRow[i:])
				wo0 := binary.LittleEndian.Uint64(woRow[i:])
				w1 := binary.LittleEndian.Uint64(wRow[i+8:])
				wo1 := binary.LittleEndian.Uint64(woRow[i+8:])
				d0 := (w0 ^ wo0) & 0x00FFFFFF00FFFFFF
				d1 := (w1 ^ wo1) & 0x00FFFFFF00FFFFFF
				if (d0 | d1) == 0 {
					continue
				}
				shows = true
				if d0 != 0 {
					if d0&0x00FFFFFF != 0 {
						p0 := uint32(w0)
						binary.LittleEndian.PutUint32(oRow[i:], (p0&0x0000FF00)|((p0&0x000000FF)<<16)|((p0&0x00FF0000)>>16)|0xFF000000)
					}
					if d0>>32 != 0 {
						p1 := uint32(w0 >> 32)
						binary.LittleEndian.PutUint32(oRow[i+4:], (p1&0x0000FF00)|((p1&0x000000FF)<<16)|((p1&0x00FF0000)>>16)|0xFF000000)
					}
				}
				if d1 != 0 {
					if d1&0x00FFFFFF != 0 {
						p0 := uint32(w1)
						binary.LittleEndian.PutUint32(oRow[i+8:], (p0&0x0000FF00)|((p0&0x000000FF)<<16)|((p0&0x00FF0000)>>16)|0xFF000000)
					}
					if d1>>32 != 0 {
						p1 := uint32(w1 >> 32)
						binary.LittleEndian.PutUint32(oRow[i+12:], (p1&0x0000FF00)|((p1&0x000000FF)<<16)|((p1&0x00FF0000)>>16)|0xFF000000)
					}
				}
			}
			for ; i+8 <= span; i += 8 {
				w64 := binary.LittleEndian.Uint64(wRow[i:])
				wo64 := binary.LittleEndian.Uint64(woRow[i:])
				diff := (w64 ^ wo64) & 0x00FFFFFF00FFFFFF
				if diff == 0 {
					continue
				}
				shows = true
				if diff&0x00FFFFFF != 0 {
					p0 := uint32(w64)
					binary.LittleEndian.PutUint32(oRow[i:], (p0&0x0000FF00)|((p0&0x000000FF)<<16)|((p0&0x00FF0000)>>16)|0xFF000000)
				}
				if diff>>32 != 0 {
					p1 := uint32(w64 >> 32)
					binary.LittleEndian.PutUint32(oRow[i+4:], (p1&0x0000FF00)|((p1&0x000000FF)<<16)|((p1&0x00FF0000)>>16)|0xFF000000)
				}
			}
			for ; i < span; i += 4 {
				wPix := binary.LittleEndian.Uint32(wRow[i:])
				woPix := binary.LittleEndian.Uint32(woRow[i:])
				if (wPix^woPix)&0x00FFFFFF == 0 {
					continue
				}
				binary.LittleEndian.PutUint32(oRow[i:], (wPix&0x0000FF00)|((wPix&0x000000FF)<<16)|((wPix&0x00FF0000)>>16)|0xFF000000)
				shows = true
			}
		} else {
			for ; i+16 <= span; i += 16 {
				w0 := binary.LittleEndian.Uint64(wRow[i:])
				wo0 := binary.LittleEndian.Uint64(woRow[i:])
				w1 := binary.LittleEndian.Uint64(wRow[i+8:])
				wo1 := binary.LittleEndian.Uint64(woRow[i+8:])
				d0 := (w0 ^ wo0) & 0x00FFFFFF00FFFFFF
				d1 := (w1 ^ wo1) & 0x00FFFFFF00FFFFFF
				if (d0 | d1) == 0 {
					continue
				}
				shows = true
				if d0 != 0 {
					if d0&0x00FFFFFF != 0 {
						binary.LittleEndian.PutUint32(oRow[i:], uint32(w0)|0xFF000000)
					}
					if d0>>32 != 0 {
						binary.LittleEndian.PutUint32(oRow[i+4:], uint32(w0>>32)|0xFF000000)
					}
				}
				if d1 != 0 {
					if d1&0x00FFFFFF != 0 {
						binary.LittleEndian.PutUint32(oRow[i+8:], uint32(w1)|0xFF000000)
					}
					if d1>>32 != 0 {
						binary.LittleEndian.PutUint32(oRow[i+12:], uint32(w1>>32)|0xFF000000)
					}
				}
			}
			for ; i+8 <= span; i += 8 {
				w64 := binary.LittleEndian.Uint64(wRow[i:])
				wo64 := binary.LittleEndian.Uint64(woRow[i:])
				diff := (w64 ^ wo64) & 0x00FFFFFF00FFFFFF
				if diff == 0 {
					continue
				}
				shows = true
				if diff&0x00FFFFFF != 0 {
					binary.LittleEndian.PutUint32(oRow[i:], uint32(w64)|0xFF000000)
				}
				if diff>>32 != 0 {
					binary.LittleEndian.PutUint32(oRow[i+4:], uint32(w64>>32)|0xFF000000)
				}
			}
			for ; i < span; i += 4 {
				wPix := binary.LittleEndian.Uint32(wRow[i:])
				woPix := binary.LittleEndian.Uint32(woRow[i:])
				if (wPix^woPix)&0x00FFFFFF == 0 {
					continue
				}
				binary.LittleEndian.PutUint32(oRow[i:], wPix|0xFF000000)
				shows = true
			}
		}
	}
	return out, shows
}
