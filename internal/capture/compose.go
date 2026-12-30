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
	// yuvYOffTab pre-bakes yuvClampOff<<8 so (c + chroma)>>8 indexes the
	// pre-shifted BGRA clamp tables directly without per-channel offset
	// additions or shifts.
	yuvYTab     [256]int32
	yuvYOffTab  [256]int32
	yuvBUTab    [256]int32
	yuvGUTab    [256]int32
	yuvGVTab    [256]int32
	yuvRVTab    [256]int32
	yuvClampTab [1024]byte
	yuvClampB   [1024]uint32
	yuvClampG   [1024]uint32
	yuvClampR   [1024]uint32

	// BT.709 video-range BGRA-to-NV12 lookup tables matching
	// (47*r+157*g+16*b+128)>>8+16 and the U/V equivalents bit-for-bit.
	bgraYRTab [256]int32
	bgraYGTab [256]int32
	bgraYBTab [256]int32
	bgraURTab [256]int32
	bgraUGTab [256]int32
	bgraUBTab [256]int32
	bgraVRTab [256]int32
	bgraVGTab [256]int32
	bgraVBTab [256]int32
)

const yuvClampOff = 384

func init() {
	for i := range 256 {
		yuvYTab[i] = int32(298*(i-16) + 128)
		yuvYOffTab[i] = yuvYTab[i] + (yuvClampOff << 8)
		d := int32(i - 128)
		yuvBUTab[i] = 541 * d
		yuvGUTab[i] = -55 * d
		yuvGVTab[i] = -136 * d
		yuvRVTab[i] = 459 * d

		v := int32(i)
		bgraYRTab[i] = 47*v + 128 + (16 << 8)
		bgraYGTab[i] = 157 * v
		bgraYBTab[i] = 16 * v
		bgraURTab[i] = -26*v + 128 + (128 << 8)
		bgraUGTab[i] = -87 * v
		bgraUBTab[i] = 112 * v
		bgraVRTab[i] = 112*v + 128 + (128 << 8)
		bgraVGTab[i] = -102 * v
		bgraVBTab[i] = -10 * v
	}
	for i := range yuvClampTab {
		v := i - yuvClampOff
		var c byte
		if v < 0 {
			c = 0
		} else if v > 255 {
			c = 255
		} else {
			c = byte(v)
		}
		yuvClampTab[i] = c
		yuvClampB[i] = uint32(c)
		yuvClampG[i] = uint32(c) << 8
		yuvClampR[i] = (uint32(c) << 16) | 0xFF000000
	}
}

func getScaleMap(n, size int) (*[]int, []int) {
	return getScaleMapScaled(n, size, 1)
}

func getScaleMapScaled(n, size, scale int) (*[]int, []int) {
	p := scalePool.Get().(*[]int)
	m := *p
	if cap(m) < n {
		m = make([]int, n)
	} else {
		m = m[:n]
	}
	for i := range m {
		m[i] = min((2*i+1)*size/(2*n), size-1) * scale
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
		scale := 1
		if src.Format == codec.BGRA {
			scale = 4
		}
		sxP, sx = getScaleMapScaled(rw, src.Width, scale)
		defer putScaleMap(sxP)
	}
	if !sameH {
		syP, sy = getScaleMap(rh, src.Height)
		defer putScaleMap(syP)
	}

	switch {
	case dst.Format == codec.BGRA && src.Format == codec.BGRA:
		drawBGRA(dst, src, r, rw, rh, sameW, sameH, sx, sy)
	case dst.Format == codec.NV12 && src.Format == codec.NV12:
		drawNV12(dst, src, r, rw, rh, sameW, sameH, sx, sy)
	case dst.Format == codec.BGRA && src.Format == codec.NV12:
		if sameW && sameH {
			drawNV12ToBGRA1to1(dst, src, r, rw, rh)
		} else {
			drawNV12ToBGRAScaled(dst, src, r, rw, rh, sameW, sameH, sx, sy)
		}
	case dst.Format == codec.NV12 && src.Format == codec.BGRA:
		if sameW {
			drawBGRAToNV12SameW(dst, src, r, rw, rh, sameH, sy)
		} else {
			drawBGRAToNV12Scaled(dst, src, r, rw, rh, sameH, sx, sy)
		}
	}
}

func drawBGRA(dst *codec.Frame, src codec.Frame, r image.Rectangle, rw, rh int, sameW, sameH bool, sx, sy []int) {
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
	srcRowBytes := src.Width * 4
	prevFrom := -1
	var prevDrow []byte
	for y := range rh {
		from := y
		if !sameH {
			from = sy[y]
		}
		drow := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4 : (r.Min.Y+y)*ds+r.Min.X*4+rowBytes]
		if from == prevFrom {
			copy(drow, prevDrow)
			continue
		}
		srow := src.Data[from*ss : from*ss+srcRowBytes]
		if sameW {
			copy(drow, srow[:rowBytes])
		} else {
			d := drow
			xs := sx
			for len(xs) >= 4 && len(d) >= 16 {
				_ = xs[3]
				_ = d[15]
				v0 := binary.LittleEndian.Uint32(srow[xs[0]:])
				v1 := binary.LittleEndian.Uint32(srow[xs[1]:])
				v2 := binary.LittleEndian.Uint32(srow[xs[2]:])
				v3 := binary.LittleEndian.Uint32(srow[xs[3]:])
				binary.LittleEndian.PutUint64(d[0:], uint64(v0)|uint64(v1)<<32)
				binary.LittleEndian.PutUint64(d[8:], uint64(v2)|uint64(v3)<<32)
				xs = xs[4:]
				d = d[16:]
			}
			for i, off := range xs {
				binary.LittleEndian.PutUint32(d[i*4:], binary.LittleEndian.Uint32(srow[off:]))
			}
		}
		prevFrom = from
		prevDrow = drow
	}
}

func drawNV12(dst *codec.Frame, src codec.Frame, r image.Rectangle, rw, rh int, sameW, sameH bool, sx, sy []int) {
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
		prevFrom := -1
		var prevDrow []byte
		for y := range rh {
			from := y
			if !sameH {
				from = sy[y]
			}
			drow := dst.Data[(r.Min.Y+y)*yd+r.Min.X : (r.Min.Y+y)*yd+r.Min.X+rw]
			if from == prevFrom {
				copy(drow, prevDrow)
				continue
			}
			srow := src.Data[from*ys : from*ys+src.Width]
			if sameW {
				copy(drow, srow[:rw])
			} else {
				d := drow
				xs := sx
				for len(xs) >= 4 && len(d) >= 4 {
					_ = xs[3]
					_ = d[3]
					d[0] = srow[xs[0]]
					d[1] = srow[xs[1]]
					d[2] = srow[xs[2]]
					d[3] = srow[xs[3]]
					xs = xs[4:]
					d = d[4:]
				}
				for i, off := range xs {
					d[i] = srow[off]
				}
			}
			prevFrom = from
			prevDrow = drow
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
		cxP, cx = getScaleMapScaled(cw, srcCW, 2)
		defer putScaleMap(cxP)
	}
	if !sameCH {
		cyP, cy = getScaleMap(ch, srcCH)
		defer putScaleMap(cyP)
	}
	uvBytes := cw * 2
	srcUVBytes := srcCW * 2
	prevFrom := -1
	var prevDrow []byte
	for y := range ch {
		from := y
		if !sameCH {
			from = cy[y]
		}
		drow := duv[(r.Min.Y/2+y)*ud+r.Min.X/2*2 : (r.Min.Y/2+y)*ud+r.Min.X/2*2+uvBytes]
		if from == prevFrom {
			copy(drow, prevDrow)
			continue
		}
		srow := suv[from*us : from*us+srcUVBytes]
		if sameCW {
			copy(drow, srow[:uvBytes])
		} else {
			d := drow
			xs := cx
			for len(xs) >= 4 && len(d) >= 8 {
				_ = xs[3]
				_ = d[7]
				v0 := uint64(binary.LittleEndian.Uint16(srow[xs[0]:]))
				v1 := uint64(binary.LittleEndian.Uint16(srow[xs[1]:]))
				v2 := uint64(binary.LittleEndian.Uint16(srow[xs[2]:]))
				v3 := uint64(binary.LittleEndian.Uint16(srow[xs[3]:]))
				binary.LittleEndian.PutUint64(d, v0|v1<<16|v2<<32|v3<<48)
				xs = xs[4:]
				d = d[8:]
			}
			for i, off := range xs {
				binary.LittleEndian.PutUint16(d[i*2:], binary.LittleEndian.Uint16(srow[off:]))
			}
		}
		prevFrom = from
		prevDrow = drow
	}
}

func drawNV12ToBGRA1to1(dst *codec.Frame, src codec.Frame, r image.Rectangle, rw, rh int) {
	ys, ds := stride(src), stride(*dst)
	suv, us := uvPlane(src)
	rowBytes := rw * 4
	evenW, evenH := rw&^1, rh&^1
	for y := 0; y < evenH; y += 2 {
		yrow0 := src.Data[y*ys : y*ys+rw]
		yrow1 := src.Data[(y+1)*ys : (y+1)*ys+rw]
		uvrow := suv[(y/2)*us:]
		drow0 := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4 : (r.Min.Y+y)*ds+r.Min.X*4+rowBytes]
		drow1 := dst.Data[(r.Min.Y+y+1)*ds+r.Min.X*4 : (r.Min.Y+y+1)*ds+r.Min.X*4+rowBytes]
		y0, y1 := yrow0[:evenW], yrow1[:evenW]
		uv := uvrow[:evenW]
		d0, d1 := drow0[:evenW*4], drow1[:evenW*4]
		for len(y0) >= 4 && len(y1) >= 4 && len(uv) >= 4 && len(d0) >= 16 && len(d1) >= 16 {
			_ = y0[3]
			_ = y1[3]
			_ = uv[3]
			_ = d0[15]
			_ = d1[15]

			u0, v0 := uv[0], uv[1]
			bu0 := yuvBUTab[u0]
			guv0 := yuvGUTab[u0] + yuvGVTab[v0]
			rv0 := yuvRVTab[v0]

			c00 := yuvYOffTab[y0[0]]
			p00 := yuvClampB[uint((c00+bu0)>>8)&1023] |
				yuvClampG[uint((c00+guv0)>>8)&1023] |
				yuvClampR[uint((c00+rv0)>>8)&1023]
			c10 := yuvYOffTab[y0[1]]
			p10 := yuvClampB[uint((c10+bu0)>>8)&1023] |
				yuvClampG[uint((c10+guv0)>>8)&1023] |
				yuvClampR[uint((c10+rv0)>>8)&1023]
			binary.LittleEndian.PutUint64(d0[0:], uint64(p00)|uint64(p10)<<32)

			c01 := yuvYOffTab[y1[0]]
			p01 := yuvClampB[uint((c01+bu0)>>8)&1023] |
				yuvClampG[uint((c01+guv0)>>8)&1023] |
				yuvClampR[uint((c01+rv0)>>8)&1023]
			c11 := yuvYOffTab[y1[1]]
			p11 := yuvClampB[uint((c11+bu0)>>8)&1023] |
				yuvClampG[uint((c11+guv0)>>8)&1023] |
				yuvClampR[uint((c11+rv0)>>8)&1023]
			binary.LittleEndian.PutUint64(d1[0:], uint64(p01)|uint64(p11)<<32)

			u1, v1 := uv[2], uv[3]
			bu1 := yuvBUTab[u1]
			guv1 := yuvGUTab[u1] + yuvGVTab[v1]
			rv1 := yuvRVTab[v1]

			c20 := yuvYOffTab[y0[2]]
			p20 := yuvClampB[uint((c20+bu1)>>8)&1023] |
				yuvClampG[uint((c20+guv1)>>8)&1023] |
				yuvClampR[uint((c20+rv1)>>8)&1023]
			c30 := yuvYOffTab[y0[3]]
			p30 := yuvClampB[uint((c30+bu1)>>8)&1023] |
				yuvClampG[uint((c30+guv1)>>8)&1023] |
				yuvClampR[uint((c30+rv1)>>8)&1023]
			binary.LittleEndian.PutUint64(d0[8:], uint64(p20)|uint64(p30)<<32)

			c21 := yuvYOffTab[y1[2]]
			p21 := yuvClampB[uint((c21+bu1)>>8)&1023] |
				yuvClampG[uint((c21+guv1)>>8)&1023] |
				yuvClampR[uint((c21+rv1)>>8)&1023]
			c31 := yuvYOffTab[y1[3]]
			p31 := yuvClampB[uint((c31+bu1)>>8)&1023] |
				yuvClampG[uint((c31+guv1)>>8)&1023] |
				yuvClampR[uint((c31+rv1)>>8)&1023]
			binary.LittleEndian.PutUint64(d1[8:], uint64(p21)|uint64(p31)<<32)

			y0 = y0[4:]
			y1 = y1[4:]
			uv = uv[4:]
			d0 = d0[16:]
			d1 = d1[16:]
		}
		for len(y0) >= 2 && len(y1) >= 2 && len(uv) >= 2 && len(d0) >= 8 && len(d1) >= 8 {
			u, v := uv[0], uv[1]
			bu := yuvBUTab[u]
			guv := yuvGUTab[u] + yuvGVTab[v]
			rv := yuvRVTab[v]

			c00 := yuvYOffTab[y0[0]]
			p00 := yuvClampB[uint((c00+bu)>>8)&1023] |
				yuvClampG[uint((c00+guv)>>8)&1023] |
				yuvClampR[uint((c00+rv)>>8)&1023]
			c10 := yuvYOffTab[y0[1]]
			p10 := yuvClampB[uint((c10+bu)>>8)&1023] |
				yuvClampG[uint((c10+guv)>>8)&1023] |
				yuvClampR[uint((c10+rv)>>8)&1023]
			binary.LittleEndian.PutUint64(d0, uint64(p00)|uint64(p10)<<32)

			c01 := yuvYOffTab[y1[0]]
			p01 := yuvClampB[uint((c01+bu)>>8)&1023] |
				yuvClampG[uint((c01+guv)>>8)&1023] |
				yuvClampR[uint((c01+rv)>>8)&1023]
			c11 := yuvYOffTab[y1[1]]
			p11 := yuvClampB[uint((c11+bu)>>8)&1023] |
				yuvClampG[uint((c11+guv)>>8)&1023] |
				yuvClampR[uint((c11+rv)>>8)&1023]
			binary.LittleEndian.PutUint64(d1, uint64(p01)|uint64(p11)<<32)

			y0 = y0[2:]
			y1 = y1[2:]
			uv = uv[2:]
			d0 = d0[8:]
			d1 = d1[8:]
		}
		if evenW < rw {
			u, v := uvrow[evenW], uvrow[evenW+1]
			bu := yuvBUTab[u]
			guv := yuvGUTab[u] + yuvGVTab[v]
			rv := yuvRVTab[v]
			o := evenW * 4

			c0 := yuvYOffTab[yrow0[evenW]]
			binary.LittleEndian.PutUint32(drow0[o:],
				yuvClampB[uint((c0+bu)>>8)&1023]|
					yuvClampG[uint((c0+guv)>>8)&1023]|
					yuvClampR[uint((c0+rv)>>8)&1023])

			c1 := yuvYOffTab[yrow1[evenW]]
			binary.LittleEndian.PutUint32(drow1[o:],
				yuvClampB[uint((c1+bu)>>8)&1023]|
					yuvClampG[uint((c1+guv)>>8)&1023]|
					yuvClampR[uint((c1+rv)>>8)&1023])
		}
	}
	if evenH < rh {
		yrow := src.Data[evenH*ys : evenH*ys+rw]
		uvrow := suv[(evenH/2)*us:]
		drow := dst.Data[(r.Min.Y+evenH)*ds+r.Min.X*4 : (r.Min.Y+evenH)*ds+r.Min.X*4+rowBytes]
		_ = drow[rowBytes-1]
		for x := range rw {
			uv := x &^ 1
			u, v := uvrow[uv], uvrow[uv+1]
			c := yuvYOffTab[yrow[x]]
			binary.LittleEndian.PutUint32(drow[x*4:],
				yuvClampB[uint((c+yuvBUTab[u])>>8)&1023]|
					yuvClampG[uint((c+yuvGUTab[u]+yuvGVTab[v])>>8)&1023]|
					yuvClampR[uint((c+yuvRVTab[v])>>8)&1023])
		}
	}
}

func drawNV12ToBGRAScaled(dst *codec.Frame, src codec.Frame, r image.Rectangle, rw, rh int, sameW, sameH bool, sx, sy []int) {
	ys, ds := stride(src), stride(*dst)
	suv, us := uvPlane(src)
	rowBytes := rw * 4
	prevFrom := -1
	var prevDrow []byte
	evenW := rw &^ 1
	for y := range rh {
		from := y
		if !sameH {
			from = sy[y]
		}
		drow := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4 : (r.Min.Y+y)*ds+r.Min.X*4+rowBytes]
		if from == prevFrom {
			copy(drow, prevDrow)
			continue
		}
		yrow := src.Data[from*ys : from*ys+src.Width]
		uvrow := suv[(from/2)*us:]
		_ = drow[rowBytes-1]
		if sameW {
			for x := 0; x < evenW; x += 2 {
				u, v := uvrow[x], uvrow[x+1]
				bu := yuvBUTab[u]
				guv := yuvGUTab[u] + yuvGVTab[v]
				rv := yuvRVTab[v]

				c0 := yuvYOffTab[yrow[x]]
				p0 := yuvClampB[uint((c0+bu)>>8)&1023] |
					yuvClampG[uint((c0+guv)>>8)&1023] |
					yuvClampR[uint((c0+rv)>>8)&1023]

				c1 := yuvYOffTab[yrow[x+1]]
				p1 := yuvClampB[uint((c1+bu)>>8)&1023] |
					yuvClampG[uint((c1+guv)>>8)&1023] |
					yuvClampR[uint((c1+rv)>>8)&1023]
				binary.LittleEndian.PutUint64(drow[x*4:], uint64(p0)|uint64(p1)<<32)
			}
			if evenW < rw {
				u, v := uvrow[evenW], uvrow[evenW+1]
				c := yuvYOffTab[yrow[evenW]]
				binary.LittleEndian.PutUint32(drow[evenW*4:],
					yuvClampB[uint((c+yuvBUTab[u])>>8)&1023]|
						yuvClampG[uint((c+yuvGUTab[u]+yuvGVTab[v])>>8)&1023]|
						yuvClampR[uint((c+yuvRVTab[v])>>8)&1023])
			}
		} else {
			xs := sx
			d := drow
			for len(xs) >= 2 && len(d) >= 8 {
				_ = xs[1]
				_ = d[7]
				fx0, fx1 := xs[0], xs[1]
				uv0, uv1 := fx0&^1, fx1&^1
				u0, v0 := uvrow[uv0], uvrow[uv0+1]
				bu0 := yuvBUTab[u0]
				guv0 := yuvGUTab[u0] + yuvGVTab[v0]
				rv0 := yuvRVTab[v0]
				c0 := yuvYOffTab[yrow[fx0]]
				p0 := yuvClampB[uint((c0+bu0)>>8)&1023] |
					yuvClampG[uint((c0+guv0)>>8)&1023] |
					yuvClampR[uint((c0+rv0)>>8)&1023]

				c1 := yuvYOffTab[yrow[fx1]]
				var p1 uint32
				if uv1 == uv0 {
					p1 = yuvClampB[uint((c1+bu0)>>8)&1023] |
						yuvClampG[uint((c1+guv0)>>8)&1023] |
						yuvClampR[uint((c1+rv0)>>8)&1023]
				} else {
					u1, v1 := uvrow[uv1], uvrow[uv1+1]
					p1 = yuvClampB[uint((c1+yuvBUTab[u1])>>8)&1023] |
						yuvClampG[uint((c1+yuvGUTab[u1]+yuvGVTab[v1])>>8)&1023] |
						yuvClampR[uint((c1+yuvRVTab[v1])>>8)&1023]
				}
				binary.LittleEndian.PutUint64(d, uint64(p0)|uint64(p1)<<32)
				xs = xs[2:]
				d = d[8:]
			}
			if len(xs) == 1 && len(d) >= 4 {
				fx := xs[0]
				uv := fx &^ 1
				u, v := uvrow[uv], uvrow[uv+1]
				c := yuvYOffTab[yrow[fx]]
				binary.LittleEndian.PutUint32(d,
					yuvClampB[uint((c+yuvBUTab[u])>>8)&1023]|
						yuvClampG[uint((c+yuvGUTab[u]+yuvGVTab[v])>>8)&1023]|
						yuvClampR[uint((c+yuvRVTab[v])>>8)&1023])
			}
		}
		prevFrom = from
		prevDrow = drow
	}
}

func drawBGRAToNV12SameW(dst *codec.Frame, src codec.Frame, r image.Rectangle, rw, rh int, sameH bool, sy []int) {
	ss, yd := stride(src), stride(*dst)
	duv, ud := uvPlane(*dst)
	srcRowBytes := src.Width * 4
	evenW := rw &^ 1
	for y := range rh {
		from := y
		if !sameH {
			from = sy[y]
		}
		srow := src.Data[from*ss : from*ss+srcRowBytes]
		drow := dst.Data[(r.Min.Y+y)*yd+r.Min.X : (r.Min.Y+y)*yd+r.Min.X+rw]
		if y&1 == 0 {
			uvrow := duv[(r.Min.Y+y)/2*ud+(r.Min.X/2)*2:]
			s := srow[:rw*4]
			d := drow[:evenW]
			uv := uvrow[:evenW]
			for len(d) >= 4 && len(uv) >= 4 && len(s) >= 16 {
				_ = s[15]
				_ = d[3]
				_ = uv[3]
				b0, g0, r0 := s[0], s[1], s[2]
				b1, g1, r1 := s[4], s[5], s[6]
				b2, g2, r2 := s[8], s[9], s[10]
				b3, g3, r3 := s[12], s[13], s[14]
				s = s[16:]

				y0 := uint32((bgraYRTab[r0] + bgraYGTab[g0] + bgraYBTab[b0]) >> 8)
				y1 := uint32((bgraYRTab[r1] + bgraYGTab[g1] + bgraYBTab[b1]) >> 8)
				y2 := uint32((bgraYRTab[r2] + bgraYGTab[g2] + bgraYBTab[b2]) >> 8)
				y3 := uint32((bgraYRTab[r3] + bgraYGTab[g3] + bgraYBTab[b3]) >> 8)
				binary.LittleEndian.PutUint32(d, y0|y1<<8|y2<<16|y3<<24)
				d = d[4:]

				u0 := uint32((bgraURTab[r0] + bgraUGTab[g0] + bgraUBTab[b0]) >> 8)
				v0 := uint32((bgraVRTab[r0] + bgraVGTab[g0] + bgraVBTab[b0]) >> 8)
				u2 := uint32((bgraURTab[r2] + bgraUGTab[g2] + bgraUBTab[b2]) >> 8)
				v2 := uint32((bgraVRTab[r2] + bgraVGTab[g2] + bgraVBTab[b2]) >> 8)
				binary.LittleEndian.PutUint32(uv, u0|v0<<8|u2<<16|v2<<24)
				uv = uv[4:]
			}
			for len(d) >= 2 && len(uv) >= 2 && len(s) >= 8 {
				b0, g0, r0 := s[0], s[1], s[2]
				b1, g1, r1 := s[4], s[5], s[6]
				s = s[8:]
				d[0] = byte((bgraYRTab[r0] + bgraYGTab[g0] + bgraYBTab[b0]) >> 8)
				d[1] = byte((bgraYRTab[r1] + bgraYGTab[g1] + bgraYBTab[b1]) >> 8)
				d = d[2:]
				uv[0] = byte((bgraURTab[r0] + bgraUGTab[g0] + bgraUBTab[b0]) >> 8)
				uv[1] = byte((bgraVRTab[r0] + bgraVGTab[g0] + bgraVBTab[b0]) >> 8)
				uv = uv[2:]
			}
			if evenW < rw {
				b0, g0, r0 := s[0], s[1], s[2]
				drow[evenW] = byte((bgraYRTab[r0] + bgraYGTab[g0] + bgraYBTab[b0]) >> 8)
				uvrow[evenW] = byte((bgraURTab[r0] + bgraUGTab[g0] + bgraUBTab[b0]) >> 8)
				uvrow[evenW+1] = byte((bgraVRTab[r0] + bgraVGTab[g0] + bgraVBTab[b0]) >> 8)
			}
		} else {
			s := srow[:rw*4]
			d := drow
			for len(d) >= 4 && len(s) >= 16 {
				_ = s[15]
				_ = d[3]
				y0 := uint32((bgraYRTab[s[2]] + bgraYGTab[s[1]] + bgraYBTab[s[0]]) >> 8)
				y1 := uint32((bgraYRTab[s[6]] + bgraYGTab[s[5]] + bgraYBTab[s[4]]) >> 8)
				y2 := uint32((bgraYRTab[s[10]] + bgraYGTab[s[9]] + bgraYBTab[s[8]]) >> 8)
				y3 := uint32((bgraYRTab[s[14]] + bgraYGTab[s[13]] + bgraYBTab[s[12]]) >> 8)
				s = s[16:]
				binary.LittleEndian.PutUint32(d, y0|y1<<8|y2<<16|y3<<24)
				d = d[4:]
			}
			for len(d) > 0 && len(s) >= 4 {
				d[0] = byte((bgraYRTab[s[2]] + bgraYGTab[s[1]] + bgraYBTab[s[0]]) >> 8)
				s = s[4:]
				d = d[1:]
			}
		}
	}
}

func drawBGRAToNV12Scaled(dst *codec.Frame, src codec.Frame, r image.Rectangle, rw, rh int, sameH bool, sx, sy []int) {
	ss, yd := stride(src), stride(*dst)
	duv, ud := uvPlane(*dst)
	srcRowBytes := src.Width * 4
	evenW := rw &^ 1
	for y := range rh {
		from := y
		if !sameH {
			from = sy[y]
		}
		srow := src.Data[from*ss : from*ss+srcRowBytes]
		drow := dst.Data[(r.Min.Y+y)*yd+r.Min.X : (r.Min.Y+y)*yd+r.Min.X+rw]
		if y&1 == 0 {
			uvrow := duv[(r.Min.Y+y)/2*ud+(r.Min.X/2)*2:]
			xs := sx[:evenW]
			d := drow[:evenW]
			uv := uvrow[:evenW]
			for len(xs) >= 4 && len(d) >= 4 && len(uv) >= 4 {
				_ = xs[3]
				_ = d[3]
				_ = uv[3]
				px0 := binary.LittleEndian.Uint32(srow[xs[0]:])
				px1 := binary.LittleEndian.Uint32(srow[xs[1]:])
				px2 := binary.LittleEndian.Uint32(srow[xs[2]:])
				px3 := binary.LittleEndian.Uint32(srow[xs[3]:])
				xs = xs[4:]

				b0, g0, r0 := byte(px0), byte(px0>>8), byte(px0>>16)
				b1, g1, r1 := byte(px1), byte(px1>>8), byte(px1>>16)
				b2, g2, r2 := byte(px2), byte(px2>>8), byte(px2>>16)
				b3, g3, r3 := byte(px3), byte(px3>>8), byte(px3>>16)

				y0 := uint32((bgraYRTab[r0] + bgraYGTab[g0] + bgraYBTab[b0]) >> 8)
				y1 := uint32((bgraYRTab[r1] + bgraYGTab[g1] + bgraYBTab[b1]) >> 8)
				y2 := uint32((bgraYRTab[r2] + bgraYGTab[g2] + bgraYBTab[b2]) >> 8)
				y3 := uint32((bgraYRTab[r3] + bgraYGTab[g3] + bgraYBTab[b3]) >> 8)
				binary.LittleEndian.PutUint32(d, y0|y1<<8|y2<<16|y3<<24)
				d = d[4:]

				u0 := uint32((bgraURTab[r0] + bgraUGTab[g0] + bgraUBTab[b0]) >> 8)
				v0 := uint32((bgraVRTab[r0] + bgraVGTab[g0] + bgraVBTab[b0]) >> 8)
				u2 := uint32((bgraURTab[r2] + bgraUGTab[g2] + bgraUBTab[b2]) >> 8)
				v2 := uint32((bgraVRTab[r2] + bgraVGTab[g2] + bgraVBTab[b2]) >> 8)
				binary.LittleEndian.PutUint32(uv, u0|v0<<8|u2<<16|v2<<24)
				uv = uv[4:]
			}
			for len(xs) >= 2 && len(d) >= 2 && len(uv) >= 2 {
				px0 := binary.LittleEndian.Uint32(srow[xs[0]:])
				b0, g0, r0 := byte(px0), byte(px0>>8), byte(px0>>16)
				d[0] = byte((bgraYRTab[r0] + bgraYGTab[g0] + bgraYBTab[b0]) >> 8)
				uv[0] = byte((bgraURTab[r0] + bgraUGTab[g0] + bgraUBTab[b0]) >> 8)
				uv[1] = byte((bgraVRTab[r0] + bgraVGTab[g0] + bgraVBTab[b0]) >> 8)

				px1 := binary.LittleEndian.Uint32(srow[xs[1]:])
				d[1] = byte((bgraYRTab[byte(px1>>16)] + bgraYGTab[byte(px1>>8)] + bgraYBTab[byte(px1)]) >> 8)
				xs = xs[2:]
				d = d[2:]
				uv = uv[2:]
			}
			if evenW < rw {
				px0 := binary.LittleEndian.Uint32(srow[sx[evenW]:])
				b0, g0, r0 := byte(px0), byte(px0>>8), byte(px0>>16)
				drow[evenW] = byte((bgraYRTab[r0] + bgraYGTab[g0] + bgraYBTab[b0]) >> 8)
				uvrow[evenW] = byte((bgraURTab[r0] + bgraUGTab[g0] + bgraUBTab[b0]) >> 8)
				uvrow[evenW+1] = byte((bgraVRTab[r0] + bgraVGTab[g0] + bgraVBTab[b0]) >> 8)
			}
		} else {
			xs := sx
			d := drow
			for len(xs) >= 4 && len(d) >= 4 {
				_ = xs[3]
				_ = d[3]
				px0 := binary.LittleEndian.Uint32(srow[xs[0]:])
				px1 := binary.LittleEndian.Uint32(srow[xs[1]:])
				px2 := binary.LittleEndian.Uint32(srow[xs[2]:])
				px3 := binary.LittleEndian.Uint32(srow[xs[3]:])
				xs = xs[4:]
				y0 := uint32((bgraYRTab[byte(px0>>16)] + bgraYGTab[byte(px0>>8)] + bgraYBTab[byte(px0)]) >> 8)
				y1 := uint32((bgraYRTab[byte(px1>>16)] + bgraYGTab[byte(px1>>8)] + bgraYBTab[byte(px1)]) >> 8)
				y2 := uint32((bgraYRTab[byte(px2>>16)] + bgraYGTab[byte(px2>>8)] + bgraYBTab[byte(px2)]) >> 8)
				y3 := uint32((bgraYRTab[byte(px3>>16)] + bgraYGTab[byte(px3>>8)] + bgraYBTab[byte(px3)]) >> 8)
				binary.LittleEndian.PutUint32(d, y0|y1<<8|y2<<16|y3<<24)
				d = d[4:]
			}
			for i, off := range xs {
				px := binary.LittleEndian.Uint32(srow[off:])
				d[i] = byte((bgraYRTab[byte(px>>16)] + bgraYGTab[byte(px>>8)] + bgraYBTab[byte(px)]) >> 8)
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
