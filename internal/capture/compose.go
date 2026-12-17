package capture

import (
	"image"

	"github.com/nsgo-dev/nsgo-media/codec"
)

// drawFrame draws src scaled into r of dst, nearest pixel to pixel, turning
// BGRA into NV12 and back as BT.709's video range has them where their
// formats differ. An NV12 r starts and ends on even pixels.
func drawFrame(dst *codec.Frame, src codec.Frame, r image.Rectangle) {
	r = r.Intersect(image.Rect(0, 0, dst.Width, dst.Height))
	if r.Empty() || src.Width <= 0 || src.Height <= 0 {
		return
	}
	sx := scaleMap(r.Dx(), src.Width)
	sy := scaleMap(r.Dy(), src.Height)
	switch {
	case dst.Format == codec.BGRA && src.Format == codec.BGRA:
		ss, ds := stride(src), stride(*dst)
		for y, from := range sy {
			srow := src.Data[from*ss:]
			drow := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4:]
			if src.Width == r.Dx() {
				copy(drow[:r.Dx()*4], srow[:r.Dx()*4])
				continue
			}
			for x, fx := range sx {
				copy(drow[x*4:x*4+4], srow[fx*4:fx*4+4])
			}
		}
	case dst.Format == codec.NV12 && src.Format == codec.NV12:
		ys, yd := stride(src), stride(*dst)
		for y, from := range sy {
			srow := src.Data[from*ys:]
			drow := dst.Data[(r.Min.Y+y)*yd+r.Min.X:]
			if src.Width == r.Dx() {
				copy(drow[:r.Dx()], srow[:r.Dx()])
				continue
			}
			for x, fx := range sx {
				drow[x] = srow[fx]
			}
		}
		suv, us := uvPlane(src)
		duv, ud := uvPlane(*dst)
		cx := scaleMap(r.Dx()/2, (src.Width+1)/2)
		cy := scaleMap(r.Dy()/2, (src.Height+1)/2)
		for y, from := range cy {
			srow := suv[from*us:]
			drow := duv[(r.Min.Y/2+y)*ud+r.Min.X/2*2:]
			for x, fx := range cx {
				drow[2*x], drow[2*x+1] = srow[2*fx], srow[2*fx+1]
			}
		}
	case dst.Format == codec.BGRA && src.Format == codec.NV12:
		ys, ds := stride(src), stride(*dst)
		suv, us := uvPlane(src)
		for y, from := range sy {
			drow := dst.Data[(r.Min.Y+y)*ds+r.Min.X*4:]
			for x, fx := range sx {
				uv := (from/2)*us + fx/2*2
				b, g, rr := toRGB(src.Data[from*ys+fx], suv[uv], suv[uv+1])
				drow[x*4], drow[x*4+1], drow[x*4+2], drow[x*4+3] = b, g, rr, 255
			}
		}
	case dst.Format == codec.NV12 && src.Format == codec.BGRA:
		ss, yd := stride(src), stride(*dst)
		duv, ud := uvPlane(*dst)
		for y, from := range sy {
			srow := src.Data[from*ss:]
			drow := dst.Data[(r.Min.Y+y)*yd+r.Min.X:]
			for x, fx := range sx {
				p := srow[fx*4:]
				yy, u, v := toYUV(p[2], p[1], p[0])
				drow[x] = yy
				if y%2 == 0 && x%2 == 0 {
					i := (r.Min.Y+y)/2*ud + (r.Min.X+x)/2*2
					duv[i], duv[i+1] = u, v
				}
			}
		}
	}
}

// scaleMap maps each of n destination pixels to the source pixel of size
// it lands on.
func scaleMap(n, size int) []int {
	m := make([]int, n)
	for i := range m {
		m[i] = min((2*i+1)*size/(2*n), size-1)
	}
	return m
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
	c, d, e := 298*(int(y)-16), int(u)-128, int(v)-128
	return clampByte((c + 541*d + 128) >> 8), clampByte((c - 55*d - 136*e + 128) >> 8), clampByte((c + 459*e + 128) >> 8)
}

// toYUV turns RGB into a video-range BT.709 sample.
func toYUV(r, g, b byte) (y, u, v byte) {
	ri, gi, bi := int(r), int(g), int(b)
	y = clampByte((47*ri+157*gi+16*bi+128)>>8 + 16)
	u = clampByte((-26*ri-87*gi+112*bi+128)>>8 + 128)
	v = clampByte((112*ri-102*gi-10*bi+128)>>8 + 128)
	return y, u, v
}

func clampByte(v int) byte { return byte(max(0, min(v, 255))) }
