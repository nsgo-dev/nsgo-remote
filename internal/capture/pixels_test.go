package capture

import (
	"bytes"
	"testing"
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
