package capture

import (
	"encoding/binary"
	"image"
	"sync"

	"github.com/nsgo-dev/nsgo-media/codec"
)

var (
	scalePool = sync.Pool{
		New: func() any { return new([]int) },
	}

	// BT.709 video-range lookup tables matching toRGB bit-for-bit.
	yuvYTab  [256]int32
	yuvBUTab [256]int32
	yuvGUTab [256]int32
	yuvGVTab [256]int32
	yuvRVTab [256]int32
)

func init() {
	for i := range 256 {
		yuvYTab[i] = int32(298*(i-16) + 128)
		d := int32(i - 128)
		yuvBUTab[i] = 541 * d
		yuvGUTab[i] = -55 * d
		yuvGVTab[i] = -136 * d
		yuvRVTab[i] = 459 * d
	}
}

func getScaleMap(n, size int) (*[]int, []int) {
	p := scalePool.Get().(*[]int)
	m := *p
	if cap(m) < n {
		m = make([]int, n)
	} else {
		m = m[:n]
	}
	for i := range m {
		m[i] = min((2*i+1)*size/(2*n), size-1)
	}
	*p = m
	return p, m
}

func putScaleMap(p *[]int) {
	if cap(*p) <= 16384 {
		scalePool.Put(p)
	}
}

// drawFrame draws src scaled into r of dst, nearest pixel to pixel, turning
// BGRA into NV12 and back as BT.709's video range has them where their
// formats differ. An NV12 r starts and ends on even pixels.
func drawFrame(dst *codec.Frame, src codec.Frame, r image.Rectangle) {
	r = r.Intersect(image.Rect(0, 0, dst.Width, dst.Height))
	if r.Empty() || src.Width <= 0 || src.Height <= 0 {
		return
	}
	rw, rh := r.Dx(), r.Dy()
	sameW := src.Width == rw
	sameH := src.Height == rh

	var sxP, syP *[]int
	var sx, sy []int
	if !sameW {
		sxP, sx = getScaleMap(rw, src.Width)
		defer putScaleMap(sxP)
	}
	if !sameH {
		syP, sy = getScaleMap(rh, src.Height)
		defer putScaleMap(syP)
	}

	switch {
	case dst.Format == codec.BGRA && src.Format == codec.BGRA:
		ss, ds := stride(src), stride(*dst)
		rowBytes := rw * 4
		if sameW && sameH {
			if r.Min.X == 0 && rowBytes == ss && ss == ds {
				copy(dst.Data[r.Min.Y*ds:r.Min.Y*ds+rh*ds], src.Data[:rh*ss])
				return
			}
			for y := range rh {
				srow := src.Data[y*ss : y*ss+rowBytes]
				drow := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4:]
				copy(drow[:rowBytes], srow)
			}
			return
		}
		for y := range rh {
			from := y
			if !sameH {
				from = sy[y]
			}
			srow := src.Data[from*ss:]
			drow := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4 : (r.Min.Y+y)*ds+r.Min.X*4+rowBytes]
			if sameW {
				copy(drow, srow[:rowBytes])
				continue
			}
			_ = drow[rowBytes-1]
			for x, fx := range sx {
				v := binary.LittleEndian.Uint32(srow[fx*4:])
				binary.LittleEndian.PutUint32(drow[x*4:], v)
			}
		}

	case dst.Format == codec.NV12 && src.Format == codec.NV12:
		ys, yd := stride(src), stride(*dst)
		if sameW && sameH {
			if r.Min.X == 0 && rw == ys && ys == yd {
				copy(dst.Data[r.Min.Y*yd:r.Min.Y*yd+rh*yd], src.Data[:rh*ys])
			} else {
				for y := range rh {
					copy(dst.Data[(r.Min.Y+y)*yd+r.Min.X:(r.Min.Y+y)*yd+r.Min.X+rw], src.Data[y*ys:y*ys+rw])
				}
			}
		} else {
			for y := range rh {
				from := y
				if !sameH {
					from = sy[y]
				}
				srow := src.Data[from*ys:]
				drow := dst.Data[(r.Min.Y+y)*yd+r.Min.X : (r.Min.Y+y)*yd+r.Min.X+rw]
				if sameW {
					copy(drow, srow[:rw])
					continue
				}
				for x, fx := range sx {
					drow[x] = srow[fx]
				}
			}
		}
		suv, us := uvPlane(src)
		duv, ud := uvPlane(*dst)
		cw, ch := rw/2, rh/2
		if cw <= 0 || ch <= 0 {
			return
		}
		srcCW, srcCH := (src.Width+1)/2, (src.Height+1)/2
		sameCW := srcCW == cw
		sameCH := srcCH == ch
		if sameCW && sameCH {
			uvBytes := cw * 2
			if r.Min.X == 0 && uvBytes == us && us == ud {
				copy(duv[(r.Min.Y/2)*ud:(r.Min.Y/2+ch)*ud], suv[:ch*us])
			} else {
				for y := range ch {
					copy(duv[(r.Min.Y/2+y)*ud+r.Min.X/2*2:(r.Min.Y/2+y)*ud+r.Min.X/2*2+uvBytes], suv[y*us:y*us+uvBytes])
				}
			}
			return
		}
		var cxP, cyP *[]int
		var cx, cy []int
		if !sameCW {
			cxP, cx = getScaleMap(cw, srcCW)
			defer putScaleMap(cxP)
		}
		if !sameCH {
			cyP, cy = getScaleMap(ch, srcCH)
			defer putScaleMap(cyP)
		}
		uvBytes := cw * 2
		for y := range ch {
			from := y
			if !sameCH {
				from = cy[y]
			}
			srow := suv[from*us:]
			drow := duv[(r.Min.Y/2+y)*ud+r.Min.X/2*2 : (r.Min.Y/2+y)*ud+r.Min.X/2*2+uvBytes]
			if sameCW {
				copy(drow, srow[:uvBytes])
				continue
			}
			_ = drow[uvBytes-1]
			for x, fx := range cx {
				drow[2*x], drow[2*x+1] = srow[2*fx], srow[2*fx+1]
			}
		}

	case dst.Format == codec.BGRA && src.Format == codec.NV12:
		ys, ds := stride(src), stride(*dst)
		suv, us := uvPlane(src)
		rowBytes := rw * 4
		if sameW && sameH {
			for y := range rh {
				yrow := src.Data[y*ys : y*ys+rw]
				uvrow := suv[(y/2)*us:]
				drow := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4 : (r.Min.Y+y)*ds+r.Min.X*4+rowBytes]
				_ = drow[rowBytes-1]
				x := 0
				for ; x+1 < rw; x += 2 {
					u, v := uvrow[x], uvrow[x+1]
					bu := yuvBUTab[u]
					guv := yuvGUTab[u] + yuvGVTab[v]
					rv := yuvRVTab[v]

					c0 := yuvYTab[yrow[x]]
					o := x * 4
					drow[o] = clampByte32((c0 + bu) >> 8)
					drow[o+1] = clampByte32((c0 + guv) >> 8)
					drow[o+2] = clampByte32((c0 + rv) >> 8)
					drow[o+3] = 255

					c1 := yuvYTab[yrow[x+1]]
					drow[o+4] = clampByte32((c1 + bu) >> 8)
					drow[o+5] = clampByte32((c1 + guv) >> 8)
					drow[o+6] = clampByte32((c1 + rv) >> 8)
					drow[o+7] = 255
				}
				if x < rw {
					u, v := uvrow[x], uvrow[x+1]
					c := yuvYTab[yrow[x]]
					o := x * 4
					drow[o] = clampByte32((c + yuvBUTab[u]) >> 8)
					drow[o+1] = clampByte32((c + yuvGUTab[u] + yuvGVTab[v]) >> 8)
					drow[o+2] = clampByte32((c + yuvRVTab[v]) >> 8)
					drow[o+3] = 255
				}
			}
			return
		}
		for y := range rh {
			from := y
			if !sameH {
				from = sy[y]
			}
			yrow := src.Data[from*ys:]
			uvrow := suv[(from/2)*us:]
			drow := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4 : (r.Min.Y+y)*ds+r.Min.X*4+rowBytes]
			_ = drow[rowBytes-1]
			if sameW {
				for x := range rw {
					uv := (x &^ 1)
					u, v := uvrow[uv], uvrow[uv+1]
					c := yuvYTab[yrow[x]]
					o := x * 4
					drow[o] = clampByte32((c + yuvBUTab[u]) >> 8)
					drow[o+1] = clampByte32((c + yuvGUTab[u] + yuvGVTab[v]) >> 8)
					drow[o+2] = clampByte32((c + yuvRVTab[v]) >> 8)
					drow[o+3] = 255
				}
				continue
			}
			for x, fx := range sx {
				uv := fx &^ 1
				u, v := uvrow[uv], uvrow[uv+1]
				c := yuvYTab[yrow[fx]]
				o := x * 4
				drow[o] = clampByte32((c + yuvBUTab[u]) >> 8)
				drow[o+1] = clampByte32((c + yuvGUTab[u] + yuvGVTab[v]) >> 8)
				drow[o+2] = clampByte32((c + yuvRVTab[v]) >> 8)
				drow[o+3] = 255
			}
		}

	case dst.Format == codec.NV12 && src.Format == codec.BGRA:
		ss, yd := stride(src), stride(*dst)
		duv, ud := uvPlane(*dst)
		for y := range rh {
			from := y
			if !sameH {
				from = sy[y]
			}
			srow := src.Data[from*ss:]
			drow := dst.Data[(r.Min.Y+y)*yd+r.Min.X : (r.Min.Y+y)*yd+r.Min.X+rw]
			if y&1 == 0 {
				uvrow := duv[(r.Min.Y+y)/2*ud+(r.Min.X/2)*2:]
				if sameW {
					_ = srow[rw*4-1]
					x := 0
					for ; x+1 < rw; x += 2 {
						o := x * 4
						b0, g0, r0 := int32(srow[o]), int32(srow[o+1]), int32(srow[o+2])
						drow[x] = byte((47*r0+157*g0+16*b0+128)>>8 + 16)
						uvrow[x] = byte((-26*r0-87*g0+112*b0+128)>>8 + 128)
						uvrow[x+1] = byte((112*r0-102*g0-10*b0+128)>>8 + 128)

						b1, g1, r1 := int32(srow[o+4]), int32(srow[o+5]), int32(srow[o+6])
						drow[x+1] = byte((47*r1+157*g1+16*b1+128)>>8 + 16)
					}
					if x < rw {
						o := x * 4
						b0, g0, r0 := int32(srow[o]), int32(srow[o+1]), int32(srow[o+2])
						drow[x] = byte((47*r0+157*g0+16*b0+128)>>8 + 16)
						uvrow[x] = byte((-26*r0-87*g0+112*b0+128)>>8 + 128)
						uvrow[x+1] = byte((112*r0-102*g0-10*b0+128)>>8 + 128)
					}
				} else {
					for x, fx := range sx {
						o := fx * 4
						b0, g0, r0 := int32(srow[o]), int32(srow[o+1]), int32(srow[o+2])
						drow[x] = byte((47*r0+157*g0+16*b0+128)>>8 + 16)
						if x&1 == 0 {
							uvrow[x] = byte((-26*r0-87*g0+112*b0+128)>>8 + 128)
							uvrow[x+1] = byte((112*r0-102*g0-10*b0+128)>>8 + 128)
						}
					}
				}
			} else {
				if sameW {
					_ = srow[rw*4-1]
					for x := range rw {
						o := x * 4
						b0, g0, r0 := int32(srow[o]), int32(srow[o+1]), int32(srow[o+2])
						drow[x] = byte((47*r0+157*g0+16*b0+128)>>8 + 16)
					}
				} else {
					for x, fx := range sx {
						o := fx * 4
						b0, g0, r0 := int32(srow[o]), int32(srow[o+1]), int32(srow[o+2])
						drow[x] = byte((47*r0+157*g0+16*b0+128)>>8 + 16)
					}
				}
			}
		}
	}
}

func stride(f codec.Frame) int {
	if f.Stride > 0 {
		return f.Stride
	}
	if f.Format == codec.NV12 {
		return f.Width
	}
	return f.Width * 4
}

// uvPlane returns an NV12 frame's chroma plane and its stride.
func uvPlane(f codec.Frame) ([]byte, int) {
	s := f.UVStride
	if s <= 0 {
		s = stride(f)
	}
	if f.UV != nil {
		return f.UV, s
	}
	return f.Data[stride(f)*f.Height:], s
}

// toRGB turns a video-range BT.709 sample into BGR.
func toRGB(y, u, v byte) (b, g, r byte) {
	c := yuvYTab[y]
	return clampByte32((c + yuvBUTab[u]) >> 8), clampByte32((c + yuvGUTab[u] + yuvGVTab[v]) >> 8), clampByte32((c + yuvRVTab[v]) >> 8)
}

func clampByte32(v int32) byte {
	if uint32(v) <= 255 {
		return byte(v)
	}
	if v < 0 {
		return 0
	}
	return 255
}
