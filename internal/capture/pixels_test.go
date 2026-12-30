package capture

import (
	"bytes"
	"image"
	"testing"

	"github.com/nsgo-dev/nsgo-media/codec"
)

func TestSwapRB(t *testing.T) {
	// Two pixels a row and a byte of padding past each.
	data := []byte{1, 2, 3, 4, 5, 6, 7, 8, 99, 9, 10, 11, 12, 13, 14, 15, 16, 99}
	SwapRB(data, 2, 2, 9)
	want := []byte{3, 2, 1, 4, 7, 6, 5, 8, 99, 11, 10, 9, 12, 15, 14, 13, 16, 99}
	if !bytes.Equal(data, want) {
		t.Errorf("swapped to %v, want %v", data, want)
	}
}

func TestFlipRows(t *testing.T) {
	data := []byte{1, 1, 2, 2, 3, 3}
	flipRows(data, 3, 2)
	if want := []byte{3, 3, 2, 2, 1, 1}; !bytes.Equal(data, want) {
		t.Errorf("flipped to %v, want %v", data, want)
	}
}

func TestSwapRBAndFlipRowsParity(t *testing.T) {
	for _, tc := range []struct {
		w, h, pad int
	}{
		{1, 1, 0},
		{3, 2, 0},
		{7, 5, 3},
		{16, 4, 0},
		{33, 7, 5},
	} {
		stride := tc.w*4 + tc.pad
		orig := make([]byte, stride*tc.h)
		for i := range orig {
			orig[i] = byte(i*31 + 7)
		}

		// Reference SwapRB.
		wantSwap := bytes.Clone(orig)
		for y := range tc.h {
			row := wantSwap[y*stride : y*stride+tc.w*4]
			for i := 0; i < len(row); i += 4 {
				row[i], row[i+2] = row[i+2], row[i]
			}
		}
		gotSwap := bytes.Clone(orig)
		SwapRB(gotSwap, tc.w, tc.h, stride)
		if !bytes.Equal(gotSwap, wantSwap) {
			t.Fatalf("SwapRB(%dx%d, pad=%d) mismatch", tc.w, tc.h, tc.pad)
		}

		// Reference flipRows.
		wantFlip := bytes.Clone(orig)
		tmp := make([]byte, stride)
		for top, bottom := 0, tc.h-1; top < bottom; top, bottom = top+1, bottom-1 {
			a := wantFlip[top*stride : (top+1)*stride]
			b := wantFlip[bottom*stride : (bottom+1)*stride]
			copy(tmp, a)
			copy(a, b)
			copy(b, tmp)
		}
		gotFlip := bytes.Clone(orig)
		flipRows(gotFlip, tc.h, stride)
		if !bytes.Equal(gotFlip, wantFlip) {
			t.Fatalf("flipRows(%dx%d, stride=%d) mismatch", tc.w, tc.h, stride)
		}
	}
}

func TestYUVClampTabExact(t *testing.T) {
	for y := 0; y < 256; y += 5 {
		for u := 0; u < 256; u += 5 {
			for v := 0; v < 256; v += 5 {
				c := yuvYTab[y]
				bWant, gWant, rWant := toRGB(byte(y), byte(u), byte(v))
				bGot := yuvClampTab[uint(((c+yuvBUTab[u])>>8)+yuvClampOff)&1023]
				gGot := yuvClampTab[uint(((c+yuvGUTab[u]+yuvGVTab[v])>>8)+yuvClampOff)&1023]
				rGot := yuvClampTab[uint(((c+yuvRVTab[v])>>8)+yuvClampOff)&1023]
				if bGot != bWant || gGot != gWant || rGot != rWant {
					t.Fatalf("y=%d u=%d v=%d: got (%d,%d,%d) want (%d,%d,%d)", y, u, v, bGot, gGot, rGot, bWant, gWant, rWant)
				}
				co := yuvYOffTab[y]
				packed := yuvClampB[uint((co+yuvBUTab[u])>>8)&1023] |
					yuvClampG[uint((co+yuvGUTab[u]+yuvGVTab[v])>>8)&1023] |
					yuvClampR[uint((co+yuvRVTab[v])>>8)&1023]
				wantPacked := uint32(bWant) | uint32(gWant)<<8 | uint32(rWant)<<16 | 0xFF000000
				if packed != wantPacked {
					t.Fatalf("y=%d u=%d v=%d: packed %#08x want %#08x", y, u, v, packed, wantPacked)
				}
			}
		}
	}
}

func TestDrawFrameAllModesParity(t *testing.T) {
	// Verify all 4 format pairs across 1:1, downscale, and upscale with both
	// even and odd widths/heights (>= 16 px to exercise 8-pixel/4-pixel loops
	// and scalar tails).
	cases := []struct {
		name   string
		sw, sh int
		dw, dh int
		rx, ry int
		rw, rh int
	}{
		{"1to1_even", 20, 14, 24, 18, 2, 2, 20, 14},
		{"1to1_odd", 19, 13, 24, 18, 2, 2, 19, 13},
		{"downscale_even", 38, 24, 28, 18, 2, 2, 22, 14},
		{"downscale_odd", 37, 23, 28, 18, 2, 2, 21, 13},
		{"upscale_even", 12, 8, 32, 22, 2, 2, 26, 18},
		{"upscale_odd", 11, 7, 32, 22, 2, 2, 25, 17},
	}

	makeBGRA := func(w, h int) codec.Frame {
		s := w*4 + 8
		d := make([]byte, s*h)
		for y := range h {
			for x := range w {
				o := y*s + x*4
				d[o] = byte((x*17 + y*31) & 0xFF)
				d[o+1] = byte((x*29 + y*13 + 50) & 0xFF)
				d[o+2] = byte((x*7 + y*43 + 100) & 0xFF)
				d[o+3] = 255
			}
		}
		return codec.Frame{Format: codec.BGRA, Width: w, Height: h, Stride: s, Data: d}
	}
	makeNV12 := func(w, h int) codec.Frame {
		ys := w + 4
		uvs := ((w+1)/2)*2 + 4
		yData := make([]byte, ys*h)
		uvData := make([]byte, uvs*((h+1)/2))
		for i := range yData {
			yData[i] = byte(16 + (i*19)%220)
		}
		for i := range uvData {
			uvData[i] = byte(32 + (i*37)%192)
		}
		return codec.Frame{Format: codec.NV12, Width: w, Height: h, Stride: ys, UVStride: uvs, Data: yData, UV: uvData}
	}

	scaleIdx := func(i, n, size int) int { return min((2*i+1)*size/(2*n), size-1) }

	for _, tc := range cases {
		rect := image.Rect(tc.rx, tc.ry, tc.rx+tc.rw, tc.ry+tc.rh)
		bgraSrc := makeBGRA(tc.sw, tc.sh)
		nv12Src := makeNV12(tc.sw, tc.sh)

		// 1. BGRA -> BGRA
		dstB := makeBGRA(tc.dw, tc.dh)
		clear(dstB.Data)
		drawFrame(&dstB, bgraSrc, rect)
		for y := range tc.rh {
			sy := scaleIdx(y, tc.rh, tc.sh)
			for x := range tc.rw {
				sx := scaleIdx(x, tc.rw, tc.sw)
				so := sy*bgraSrc.Stride + sx*4
				do := (tc.ry+y)*dstB.Stride + (tc.rx+x)*4
				if !bytes.Equal(dstB.Data[do:do+4], bgraSrc.Data[so:so+4]) {
					t.Fatalf("%s BGRA->BGRA (%d,%d) mismatch", tc.name, x, y)
				}
			}
		}

		// 2. NV12 -> BGRA
		clear(dstB.Data)
		drawFrame(&dstB, nv12Src, rect)
		for y := range tc.rh {
			sy := scaleIdx(y, tc.rh, tc.sh)
			for x := range tc.rw {
				sx := scaleIdx(x, tc.rw, tc.sw)
				yv := nv12Src.Data[sy*nv12Src.Stride+sx]
				uvOff := (sy/2)*nv12Src.UVStride + (sx &^ 1)
				wb, wg, wr := toRGB(yv, nv12Src.UV[uvOff], nv12Src.UV[uvOff+1])
				do := (tc.ry+y)*dstB.Stride + (tc.rx+x)*4
				want := []byte{wb, wg, wr, 255}
				if !bytes.Equal(dstB.Data[do:do+4], want) {
					t.Fatalf("%s NV12->BGRA (%d,%d): got %v want %v", tc.name, x, y, dstB.Data[do:do+4], want)
				}
			}
		}

		// NV12 destinations require even rect bounds.
		if tc.rw&1 == 0 && tc.rh&1 == 0 {
			// 3. NV12 -> NV12
			dstN := makeNV12(tc.dw, tc.dh)
			clear(dstN.Data)
			clear(dstN.UV)
			drawFrame(&dstN, nv12Src, rect)
			for y := range tc.rh {
				sy := scaleIdx(y, tc.rh, tc.sh)
				for x := range tc.rw {
					sx := scaleIdx(x, tc.rw, tc.sw)
					if got, want := dstN.Data[(tc.ry+y)*dstN.Stride+tc.rx+x], nv12Src.Data[sy*nv12Src.Stride+sx]; got != want {
						t.Fatalf("%s NV12->NV12 Y(%d,%d) = %d want %d", tc.name, x, y, got, want)
					}
				}
			}
			cw, ch := tc.rw/2, tc.rh/2
			srcCW, srcCH := (tc.sw+1)/2, (tc.sh+1)/2
			for y := range ch {
				sy := scaleIdx(y, ch, srcCH)
				for x := range cw {
					sx := scaleIdx(x, cw, srcCW)
					so := sy*nv12Src.UVStride + sx*2
					do := (tc.ry/2+y)*dstN.UVStride + (tc.rx/2+x)*2
					if dstN.UV[do] != nv12Src.UV[so] || dstN.UV[do+1] != nv12Src.UV[so+1] {
						t.Fatalf("%s NV12->NV12 UV(%d,%d) mismatch", tc.name, x, y)
					}
				}
			}

			// 4. BGRA -> NV12
			clear(dstN.Data)
			clear(dstN.UV)
			drawFrame(&dstN, bgraSrc, rect)
			for y := range tc.rh {
				sy := scaleIdx(y, tc.rh, tc.sh)
				for x := range tc.rw {
					sx := scaleIdx(x, tc.rw, tc.sw)
					so := sy*bgraSrc.Stride + sx*4
					b, g, r := int32(bgraSrc.Data[so]), int32(bgraSrc.Data[so+1]), int32(bgraSrc.Data[so+2])
					wantY := byte((47*r+157*g+16*b+128)>>8 + 16)
					if got := dstN.Data[(tc.ry+y)*dstN.Stride+tc.rx+x]; got != wantY {
						t.Fatalf("%s BGRA->NV12 Y(%d,%d) = %d want %d", tc.name, x, y, got, wantY)
					}
					if y&1 == 0 && x&1 == 0 {
						wantU := byte((-26*r-87*g+112*b+128)>>8 + 128)
						wantV := byte((112*r-102*g-10*b+128)>>8 + 128)
						do := (tc.ry+y)/2*dstN.UVStride + (tc.rx/2)*2 + x
						if dstN.UV[do] != wantU || dstN.UV[do+1] != wantV {
							t.Fatalf("%s BGRA->NV12 UV(%d,%d) = (%d,%d) want (%d,%d)", tc.name, x, y, dstN.UV[do], dstN.UV[do+1], wantU, wantV)
						}
					}
				}
			}
		}
	}
}
