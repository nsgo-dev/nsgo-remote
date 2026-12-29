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
				_ = drow[rowBytes-1]
				_ = sx[rw-1]
				x := 0
				for ; x+4 <= rw; x += 4 {
					v0 := binary.LittleEndian.Uint32(srow[sx[x]*4:])
					v1 := binary.LittleEndian.Uint32(srow[sx[x+1]*4:])
					v2 := binary.LittleEndian.Uint32(srow[sx[x+2]*4:])
					v3 := binary.LittleEndian.Uint32(srow[sx[x+3]*4:])
					o := x * 4
					binary.LittleEndian.PutUint64(drow[o:], uint64(v0)|uint64(v1)<<32)
					binary.LittleEndian.PutUint64(drow[o+8:], uint64(v2)|uint64(v3)<<32)
				}
				for ; x < rw; x++ {
					binary.LittleEndian.PutUint32(drow[x*4:], binary.LittleEndian.Uint32(srow[sx[x]*4:]))
				}
			}
			prevFrom = from
			prevDrow = drow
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
					_ = drow[rw-1]
					_ = sx[rw-1]
					x := 0
					for ; x+4 <= rw; x += 4 {
						drow[x] = srow[sx[x]]
						drow[x+1] = srow[sx[x+1]]
						drow[x+2] = srow[sx[x+2]]
						drow[x+3] = srow[sx[x+3]]
					}
					for ; x < rw; x++ {
						drow[x] = srow[sx[x]]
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
			cxP, cx = getScaleMap(cw, srcCW)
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
				_ = drow[uvBytes-1]
				_ = cx[cw-1]
				x := 0
				for ; x+4 <= cw; x += 4 {
					v0 := binary.LittleEndian.Uint16(srow[cx[x]*2:])
					v1 := binary.LittleEndian.Uint16(srow[cx[x+1]*2:])
					v2 := binary.LittleEndian.Uint16(srow[cx[x+2]*2:])
					v3 := binary.LittleEndian.Uint16(srow[cx[x+3]*2:])
					o := x * 2
					binary.LittleEndian.PutUint16(drow[o:], v0)
					binary.LittleEndian.PutUint16(drow[o+2:], v1)
					binary.LittleEndian.PutUint16(drow[o+4:], v2)
					binary.LittleEndian.PutUint16(drow[o+6:], v3)
				}
				for ; x < cw; x++ {
					binary.LittleEndian.PutUint16(drow[x*2:], binary.LittleEndian.Uint16(srow[cx[x]*2:]))
				}
			}
			prevFrom = from
			prevDrow = drow
		}

	case dst.Format == codec.BGRA && src.Format == codec.NV12:
		ys, ds := stride(src), stride(*dst)
		suv, us := uvPlane(src)
		rowBytes := rw * 4
		if sameW && sameH {
			evenW, evenH := rw&^1, rh&^1
			for y := 0; y < evenH; y += 2 {
				yrow0 := src.Data[y*ys : y*ys+rw]
				yrow1 := src.Data[(y+1)*ys : (y+1)*ys+rw]
				uvrow := suv[(y/2)*us:]
				drow0 := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4 : (r.Min.Y+y)*ds+r.Min.X*4+rowBytes]
				drow1 := dst.Data[(r.Min.Y+y+1)*ds+r.Min.X*4 : (r.Min.Y+y+1)*ds+r.Min.X*4+rowBytes]
				_ = drow0[rowBytes-1]
				_ = drow1[rowBytes-1]
				if evenW > 0 {
					_ = yrow0[evenW-1]
					_ = yrow1[evenW-1]
					_ = uvrow[evenW-1]
				}
				for x := 0; x < evenW; x += 2 {
					u, v := uvrow[x], uvrow[x+1]
					bu := yuvBUTab[u]
					guv := yuvGUTab[u] + yuvGVTab[v]
					rv := yuvRVTab[v]
					o := x * 4

					c00 := yuvYOffTab[yrow0[x]]
					p00 := yuvClampB[uint((c00+bu)>>8)&1023] |
						yuvClampG[uint((c00+guv)>>8)&1023] |
						yuvClampR[uint((c00+rv)>>8)&1023]

					c10 := yuvYOffTab[yrow0[x+1]]
					p10 := yuvClampB[uint((c10+bu)>>8)&1023] |
						yuvClampG[uint((c10+guv)>>8)&1023] |
						yuvClampR[uint((c10+rv)>>8)&1023]
					binary.LittleEndian.PutUint64(drow0[o:], uint64(p00)|uint64(p10)<<32)

					c01 := yuvYOffTab[yrow1[x]]
					p01 := yuvClampB[uint((c01+bu)>>8)&1023] |
						yuvClampG[uint((c01+guv)>>8)&1023] |
						yuvClampR[uint((c01+rv)>>8)&1023]

					c11 := yuvYOffTab[yrow1[x+1]]
					p11 := yuvClampB[uint((c11+bu)>>8)&1023] |
						yuvClampG[uint((c11+guv)>>8)&1023] |
						yuvClampR[uint((c11+rv)>>8)&1023]
					binary.LittleEndian.PutUint64(drow1[o:], uint64(p01)|uint64(p11)<<32)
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
			return
		}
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
				_ = sx[rw-1]
				x := 0
				for ; x+2 <= rw; x += 2 {
					fx0, fx1 := sx[x], sx[x+1]
					uv0 := fx0 &^ 1
					u0, v0 := uvrow[uv0], uvrow[uv0+1]
					c0 := yuvYOffTab[yrow[fx0]]
					p0 := yuvClampB[uint((c0+yuvBUTab[u0])>>8)&1023] |
						yuvClampG[uint((c0+yuvGUTab[u0]+yuvGVTab[v0])>>8)&1023] |
						yuvClampR[uint((c0+yuvRVTab[v0])>>8)&1023]

					uv1 := fx1 &^ 1
					u1, v1 := uvrow[uv1], uvrow[uv1+1]
					c1 := yuvYOffTab[yrow[fx1]]
					p1 := yuvClampB[uint((c1+yuvBUTab[u1])>>8)&1023] |
						yuvClampG[uint((c1+yuvGUTab[u1]+yuvGVTab[v1])>>8)&1023] |
						yuvClampR[uint((c1+yuvRVTab[v1])>>8)&1023]
					binary.LittleEndian.PutUint64(drow[x*4:], uint64(p0)|uint64(p1)<<32)
				}
				if x < rw {
					fx := sx[x]
					uv := fx &^ 1
					u, v := uvrow[uv], uvrow[uv+1]
					c := yuvYOffTab[yrow[fx]]
					binary.LittleEndian.PutUint32(drow[x*4:],
						yuvClampB[uint((c+yuvBUTab[u])>>8)&1023]|
							yuvClampG[uint((c+yuvGUTab[u]+yuvGVTab[v])>>8)&1023]|
							yuvClampR[uint((c+yuvRVTab[v])>>8)&1023])
				}
			}
			prevFrom = from
			prevDrow = drow
		}

	case dst.Format == codec.NV12 && src.Format == codec.BGRA:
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
			_ = drow[rw-1]
			if y&1 == 0 {
				uvrow := duv[(r.Min.Y+y)/2*ud+(r.Min.X/2)*2:]
				if evenW > 0 {
					_ = uvrow[evenW-1]
				}
				if sameW {
					_ = srow[rw*4-1]
					x := 0
					for ; x+4 <= evenW; x += 4 {
						o := x * 4
						q0 := binary.LittleEndian.Uint64(srow[o:])
						q1 := binary.LittleEndian.Uint64(srow[o+8:])

						b0, g0, r0 := int32(q0&0xFF), int32((q0>>8)&0xFF), int32((q0>>16)&0xFF)
						b1, g1, r1 := int32((q0>>32)&0xFF), int32((q0>>40)&0xFF), int32((q0>>48)&0xFF)
						b2, g2, r2 := int32(q1&0xFF), int32((q1>>8)&0xFF), int32((q1>>16)&0xFF)
						b3, g3, r3 := int32((q1>>32)&0xFF), int32((q1>>40)&0xFF), int32((q1>>48)&0xFF)

						y0 := uint32(byte((47*r0+157*g0+16*b0+128)>>8 + 16))
						y1 := uint32(byte((47*r1+157*g1+16*b1+128)>>8 + 16))
						y2 := uint32(byte((47*r2+157*g2+16*b2+128)>>8 + 16))
						y3 := uint32(byte((47*r3+157*g3+16*b3+128)>>8 + 16))
						binary.LittleEndian.PutUint32(drow[x:], y0|y1<<8|y2<<16|y3<<24)

						u0 := uint32(byte((-26*r0-87*g0+112*b0+128)>>8 + 128))
						v0 := uint32(byte((112*r0-102*g0-10*b0+128)>>8 + 128))
						u2 := uint32(byte((-26*r2-87*g2+112*b2+128)>>8 + 128))
						v2 := uint32(byte((112*r2-102*g2-10*b2+128)>>8 + 128))
						binary.LittleEndian.PutUint32(uvrow[x:], u0|v0<<8|u2<<16|v2<<24)
					}
					for ; x < evenW; x += 2 {
						o := x * 4
						px0 := binary.LittleEndian.Uint32(srow[o:])
						b0, g0, r0 := int32(px0&0xFF), int32((px0>>8)&0xFF), int32((px0>>16)&0xFF)
						drow[x] = byte((47*r0+157*g0+16*b0+128)>>8 + 16)
						uvrow[x] = byte((-26*r0-87*g0+112*b0+128)>>8 + 128)
						uvrow[x+1] = byte((112*r0-102*g0-10*b0+128)>>8 + 128)

						px1 := binary.LittleEndian.Uint32(srow[o+4:])
						b1, g1, r1 := int32(px1&0xFF), int32((px1>>8)&0xFF), int32((px1>>16)&0xFF)
						drow[x+1] = byte((47*r1+157*g1+16*b1+128)>>8 + 16)
					}
					if evenW < rw {
						px0 := binary.LittleEndian.Uint32(srow[evenW*4:])
						b0, g0, r0 := int32(px0&0xFF), int32((px0>>8)&0xFF), int32((px0>>16)&0xFF)
						drow[evenW] = byte((47*r0+157*g0+16*b0+128)>>8 + 16)
						uvrow[evenW] = byte((-26*r0-87*g0+112*b0+128)>>8 + 128)
						uvrow[evenW+1] = byte((112*r0-102*g0-10*b0+128)>>8 + 128)
					}
				} else {
					_ = sx[rw-1]
					x := 0
					for ; x+4 <= evenW; x += 4 {
						px0 := binary.LittleEndian.Uint32(srow[sx[x]*4:])
						px1 := binary.LittleEndian.Uint32(srow[sx[x+1]*4:])
						px2 := binary.LittleEndian.Uint32(srow[sx[x+2]*4:])
						px3 := binary.LittleEndian.Uint32(srow[sx[x+3]*4:])

						b0, g0, r0 := int32(px0&0xFF), int32((px0>>8)&0xFF), int32((px0>>16)&0xFF)
						b1, g1, r1 := int32(px1&0xFF), int32((px1>>8)&0xFF), int32((px1>>16)&0xFF)
						b2, g2, r2 := int32(px2&0xFF), int32((px2>>8)&0xFF), int32((px2>>16)&0xFF)
						b3, g3, r3 := int32(px3&0xFF), int32((px3>>8)&0xFF), int32((px3>>16)&0xFF)

						y0 := uint32(byte((47*r0+157*g0+16*b0+128)>>8 + 16))
						y1 := uint32(byte((47*r1+157*g1+16*b1+128)>>8 + 16))
						y2 := uint32(byte((47*r2+157*g2+16*b2+128)>>8 + 16))
						y3 := uint32(byte((47*r3+157*g3+16*b3+128)>>8 + 16))
						binary.LittleEndian.PutUint32(drow[x:], y0|y1<<8|y2<<16|y3<<24)

						u0 := uint32(byte((-26*r0-87*g0+112*b0+128)>>8 + 128))
						v0 := uint32(byte((112*r0-102*g0-10*b0+128)>>8 + 128))
						u2 := uint32(byte((-26*r2-87*g2+112*b2+128)>>8 + 128))
						v2 := uint32(byte((112*r2-102*g2-10*b2+128)>>8 + 128))
						binary.LittleEndian.PutUint32(uvrow[x:], u0|v0<<8|u2<<16|v2<<24)
					}
					for ; x < evenW; x += 2 {
						px0 := binary.LittleEndian.Uint32(srow[sx[x]*4:])
						b0, g0, r0 := int32(px0&0xFF), int32((px0>>8)&0xFF), int32((px0>>16)&0xFF)
						drow[x] = byte((47*r0+157*g0+16*b0+128)>>8 + 16)
						uvrow[x] = byte((-26*r0-87*g0+112*b0+128)>>8 + 128)
						uvrow[x+1] = byte((112*r0-102*g0-10*b0+128)>>8 + 128)

						px1 := binary.LittleEndian.Uint32(srow[sx[x+1]*4:])
						b1, g1, r1 := int32(px1&0xFF), int32((px1>>8)&0xFF), int32((px1>>16)&0xFF)
						drow[x+1] = byte((47*r1+157*g1+16*b1+128)>>8 + 16)
					}
					if evenW < rw {
						px0 := binary.LittleEndian.Uint32(srow[sx[evenW]*4:])
						b0, g0, r0 := int32(px0&0xFF), int32((px0>>8)&0xFF), int32((px0>>16)&0xFF)
						drow[evenW] = byte((47*r0+157*g0+16*b0+128)>>8 + 16)
						uvrow[evenW] = byte((-26*r0-87*g0+112*b0+128)>>8 + 128)
						uvrow[evenW+1] = byte((112*r0-102*g0-10*b0+128)>>8 + 128)
					}
				}
			} else {
				if sameW {
					_ = srow[rw*4-1]
					x := 0
					for ; x+4 <= rw; x += 4 {
						o := x * 4
						q0 := binary.LittleEndian.Uint64(srow[o:])
						q1 := binary.LittleEndian.Uint64(srow[o+8:])
						y0 := uint32(byte((47*int32((q0>>16)&0xFF)+157*int32((q0>>8)&0xFF)+16*int32(q0&0xFF)+128)>>8 + 16))
						y1 := uint32(byte((47*int32((q0>>48)&0xFF)+157*int32((q0>>40)&0xFF)+16*int32((q0>>32)&0xFF)+128)>>8 + 16))
						y2 := uint32(byte((47*int32((q1>>16)&0xFF)+157*int32((q1>>8)&0xFF)+16*int32(q1&0xFF)+128)>>8 + 16))
						y3 := uint32(byte((47*int32((q1>>48)&0xFF)+157*int32((q1>>40)&0xFF)+16*int32((q1>>32)&0xFF)+128)>>8 + 16))
						binary.LittleEndian.PutUint32(drow[x:], y0|y1<<8|y2<<16|y3<<24)
					}
					for ; x < rw; x++ {
						px := binary.LittleEndian.Uint32(srow[x*4:])
						drow[x] = byte((47*int32((px>>16)&0xFF)+157*int32((px>>8)&0xFF)+16*int32(px&0xFF)+128)>>8 + 16)
					}
				} else {
					_ = sx[rw-1]
					x := 0
					for ; x+4 <= rw; x += 4 {
						px0 := binary.LittleEndian.Uint32(srow[sx[x]*4:])
						px1 := binary.LittleEndian.Uint32(srow[sx[x+1]*4:])
						px2 := binary.LittleEndian.Uint32(srow[sx[x+2]*4:])
						px3 := binary.LittleEndian.Uint32(srow[sx[x+3]*4:])
						y0 := uint32(byte((47*int32((px0>>16)&0xFF)+157*int32((px0>>8)&0xFF)+16*int32(px0&0xFF)+128)>>8 + 16))
						y1 := uint32(byte((47*int32((px1>>16)&0xFF)+157*int32((px1>>8)&0xFF)+16*int32(px1&0xFF)+128)>>8 + 16))
						y2 := uint32(byte((47*int32((px2>>16)&0xFF)+157*int32((px2>>8)&0xFF)+16*int32(px2&0xFF)+128)>>8 + 16))
						y3 := uint32(byte((47*int32((px3>>16)&0xFF)+157*int32((px3>>8)&0xFF)+16*int32(px3&0xFF)+128)>>8 + 16))
						binary.LittleEndian.PutUint32(drow[x:], y0|y1<<8|y2<<16|y3<<24)
					}
					for ; x < rw; x++ {
						px := binary.LittleEndian.Uint32(srow[sx[x]*4:])
						drow[x] = byte((47*int32((px>>16)&0xFF)+157*int32((px>>8)&0xFF)+16*int32(px&0xFF)+128)>>8 + 16)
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
