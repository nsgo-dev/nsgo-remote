package client

import (
	"image"
	"math"
	"slices"
	"testing"

	"github.com/nsgo-dev/nsgo-media/codec"
)

func BenchmarkNV12ToRGBA_1080p(b *testing.B) {
	const w, h = 1920, 1080
	f := &codec.Frame{
		Format:   codec.NV12,
		Width:    w,
		Height:   h,
		Stride:   w,
		UVStride: w,
		Data:     make([]byte, w*h),
		UV:       make([]byte, w*h/2),
	}
	for i := range f.Data {
		f.Data[i] = byte(16 + i%220)
	}
	for i := range f.UV {
		f.UV[i] = byte(64 + i%128)
	}
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		img := nv12ToRGBA(f)
		if img == nil {
			b.Fatal("nil")
		}
	}
}

func BenchmarkRGBAToNV12_1080p(b *testing.B) {
	const w, h = 1920, 1080
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	b.SetBytes(int64(len(img.Pix)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		f := rgbaToNV12(img)
		if f == nil {
			b.Fatal("nil")
		}
	}
}

func BenchmarkResampler_Process(b *testing.B) {
	var rs resampler
	in := make([]float32, 480*AudioChannels)
	for i := range in {
		in[i] = float32(i%100) * 0.01
	}
	out := make([]float32, 0, 512*AudioChannels)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out = rs.process(in, 1.002, out[:0])
	}
}

func BenchmarkResampler_Process_Unity(b *testing.B) {
	var rs resampler
	in := make([]float32, 480*AudioChannels)
	for i := range in {
		in[i] = float32(i%100) * 0.01
	}
	out := make([]float32, 0, 512*AudioChannels)
	b.SetBytes(int64(len(in) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out = rs.process(in, 1.0, out[:0])
	}
}

func BenchmarkFrameStore_PushNV12_FallbackRGBA_1080p(b *testing.B) {
	const w, h = 1920, 1080
	f := &codec.Frame{
		Format:   codec.NV12,
		Width:    w,
		Height:   h,
		Stride:   w,
		UVStride: w,
		Data:     make([]byte, w*h),
		UV:       make([]byte, w*h/2),
	}
	for i := range f.Data {
		f.Data[i] = byte(16 + i%220)
	}
	for i := range f.UV {
		f.UV[i] = byte(64 + i%128)
	}
	var fs frameStore
	// Warm up pool so steady-state frame reuse is measured.
	fs.pushNV12(f)
	_, _ = fs.present()
	fs.pushNV12(f)
	_, _ = fs.present()

	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fs.pushNV12(f)
		_, _ = fs.present()
	}
}

func BenchmarkPremultiplyCursor_64x64(b *testing.B) {
	const w, h = 64, 64
	pix := make([]byte, w*h*4)
	for y := range h {
		for x := range w {
			i := (y*w + x) * 4
			if x < 24 && y < 32 {
				if x == 23 || y == 31 {
					pix[i], pix[i+1], pix[i+2], pix[i+3] = 200, 150, 100, 128
				} else {
					pix[i], pix[i+1], pix[i+2], pix[i+3] = 255, 255, 255, 255
				}
			}
		}
	}
	shape := CursorShape{Width: w, Height: h, Pixels: pix}
	b.SetBytes(int64(len(pix)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		img := premultiplyCursor(shape)
		if img == nil {
			b.Fatal("nil")
		}
	}
}

func TestPremultiplyCursorExactAll(t *testing.T) {
	pix := make([]byte, 256*256*4)
	for a := range 256 {
		for c := range 256 {
			i := (a*256 + c) * 4
			pix[i] = byte(c)
			pix[i+1] = byte(255 - c)
			pix[i+2] = byte((c * 7) & 0xFF)
			pix[i+3] = byte(a)
		}
	}
	img := premultiplyCursor(CursorShape{Width: 256, Height: 256, Pixels: pix})
	if img == nil {
		t.Fatal("nil image")
	}
	for a := range 256 {
		for c := range 256 {
			i := (a*256 + c) * 4
			for ch := range 3 {
				src := uint16(pix[i+ch])
				var want byte
				switch a {
				case 0:
					want = 0
				case 255:
					want = byte(src)
				default:
					want = byte((src*uint16(a) + 127) / 255)
				}
				if got := img.Pix[i+ch]; got != want {
					t.Fatalf("a=%d c=%d ch=%d: got %d, want %d", a, c, ch, got, want)
				}
			}
			if got := img.Pix[i+3]; got != byte(a) {
				t.Fatalf("a=%d c=%d alpha: got %d, want %d", a, c, got, a)
			}
		}
	}
}

func TestNV12ToRGBAIntoParity(t *testing.T) {
	for _, dim := range [][2]int{{1, 1}, {5, 3}, {16, 12}, {33, 19}} {
		w, h := dim[0], dim[1]
		cw, ch := (w+1)/2, (h+1)/2
		f := &codec.Frame{
			Format:   codec.NV12,
			Width:    w,
			Height:   h,
			Stride:   w,
			UVStride: cw * 2,
			Data:     make([]byte, w*h),
			UV:       make([]byte, cw*2*ch),
		}
		for i := range f.Data {
			f.Data[i] = byte((i * 19) & 0xFF)
		}
		for i := range f.UV {
			f.UV[i] = byte((i * 37) & 0xFF)
		}
		got := nv12ToRGBA(f)
		// Compare against direct float streamMatrix reference.
		m := &streamMatrix
		for y := range h {
			for x := range w {
				yv := float32(f.Data[y*f.Stride+x]) / 255
				uvOff := (y/2)*f.UVStride + (x &^ 1)
				uv := float32(f.UV[uvOff]) / 255
				vv := float32(f.UV[uvOff+1]) / 255
				o := y*got.Stride + x*4
				for c := range 3 {
					val := m[c][0]*yv + m[c][1]*uv + m[c][2]*vv + m[c][3]
					want := byte(max(0, min(255, int(math.Round(float64(val)*255)))))
					diff := int(got.Pix[o+c]) - int(want)
					if diff < -1 || diff > 1 {
						t.Fatalf("%dx%d (%d,%d) ch %d: got %d want %d", w, h, x, y, c, got.Pix[o+c], want)
					}
				}
				if got.Pix[o+3] != 255 {
					t.Fatalf("%dx%d (%d,%d) alpha: got %d want 255", w, h, x, y, got.Pix[o+3])
				}
			}
		}

		// Verify pushNV12AsRGBA writes identical pixels into pooled buffer.
		var fs frameStore
		fs.pushNV12(f)
		shown, changed := fs.present()
		if !changed || shown == nil {
			t.Fatalf("%dx%d: expected frame", w, h)
		}
		if len(shown.Pix) != len(got.Pix) {
			t.Fatalf("%dx%d: pix len mismatch", w, h)
		}
		for i := range shown.Pix {
			if shown.Pix[i] != got.Pix[i] {
				t.Fatalf("%dx%d: pushNV12 pixel %d = %d, want %d", w, h, i, shown.Pix[i], got.Pix[i])
			}
		}
	}
}

func TestResamplerUnityParity(t *testing.T) {
	in := make([]float32, 480*AudioChannels)
	for i := range in {
		in[i] = float32(i%97-48) * 0.02
	}
	var fast, ref resampler
	// Reference with tiny offset forces Hermite path, or check exact values.
	got1 := fast.process(in, 1.0, nil)
	got2 := fast.process(in, 1.0, nil)
	// Exact expected: first call outputs frames [1..478] (478 frames), second outputs 480 frames.
	if len(got1) != 478*AudioChannels {
		t.Fatalf("first unity len = %d, want %d", len(got1), 478*AudioChannels)
	}
	if len(got2) != 480*AudioChannels {
		t.Fatalf("second unity len = %d, want %d", len(got2), 480*AudioChannels)
	}
	for i := range len(got1) {
		if got1[i] != in[i] {
			t.Fatalf("first unity[%d] = %v, want %v", i, got1[i], in[i])
		}
	}
	// Verify transition from unity (pos integer) to fractional step works smoothly.
	got3 := fast.process(in, 1.005, nil)
	_ = ref.process(in, 1.0, nil)
	if len(got3) == 0 {
		t.Fatal("empty fractional output after unity")
	}
}

func BenchmarkAudioSync_NoteLate(b *testing.B) {
	var sy audioSync
	for i := range audioWindow {
		sy.noteLate(0.010 + float64((i*37)%100)*0.0005)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		sy.noteLate(0.010 + float64((i*53)%100)*0.0005)
	}
}

func TestAudioSyncNoteLateParity(t *testing.T) {
	var sy audioSync
	var win []float64
	next := 0
	for step := range 500 {
		var v float64
		switch step % 4 {
		case 0:
			v = float64((step*73)%97) * 0.001
		case 1:
			v = 0.042 // duplicates
		case 2:
			v = float64(500-step) * 0.0002
		default:
			v = float64(step) * 0.0001
		}
		sy.noteLate(v)
		if len(win) < audioWindow {
			win = append(win, v)
		} else {
			win[next] = v
			next = (next + 1) % audioWindow
		}
		n := len(win)
		if full := n == audioWindow; (!full && (n < 20 || n%10 == 0)) || (full && next%10 == 0) {
			cp := slices.Clone(win)
			slices.Sort(cp)
			want := cp[(n-1)*95/100]
			if sy.lateHigh != want {
				t.Fatalf("step=%d n=%d: lateHigh=%v, want %v", step, n, sy.lateHigh, want)
			}
		}
	}
}

func TestResamplerHermiteBasisParity(t *testing.T) {
	in := make([]float32, 480*AudioChannels)
	for i := range in {
		in[i] = float32(math.Sin(float64(i)*0.07)) * 0.8
	}
	for _, step := range []float64{0.991, 1.002, 1.009} {
		var rs resampler
		// Build reference by calling hermite() directly on the same buffered stream.
		var refBuf []float32
		refBuf = append(refBuf, in[:2]...)
		refPos := 1.0
		for round := range 3 {
			got := rs.process(in, step, nil)
			refBuf = append(refBuf, in...)
			n := len(refBuf) / 2
			var want []float32
			for {
				i := int(refPos)
				if i+2 >= n {
					break
				}
				f := float32(refPos - float64(i))
				b := i * 2
				want = append(want,
					hermite(refBuf[b-2], refBuf[b], refBuf[b+2], refBuf[b+4], f),
					hermite(refBuf[b-1], refBuf[b+1], refBuf[b+3], refBuf[b+5], f),
				)
				refPos += step
			}
			keep := int(refPos) - 1
			if keep > 0 {
				refBuf = refBuf[:copy(refBuf, refBuf[min(keep, n)*2:])]
				refPos -= float64(keep)
			}
			if len(got) != len(want) {
				t.Fatalf("step=%v round=%d: len=%d want %d", step, round, len(got), len(want))
			}
			for i := range want {
				if math.Abs(float64(got[i]-want[i])) > 1e-6 {
					t.Fatalf("step=%v round=%d [%d]: got %v want %v", step, round, i, got[i], want[i])
				}
			}
		}
	}
}

func TestStreamClampTabExact(t *testing.T) {
	for y := 0; y < 256; y += 5 {
		yy := streamYTab[y]
		for u := 0; u < 256; u += 5 {
			bu := streamBUTab[u]
			gu := streamGUTab[u]
			for v := 0; v < 256; v += 5 {
				rv := streamRVTab[v]
				guv := gu + streamGVTab[v]
				rGot := streamClampTab[uint(((yy+rv)>>16)+streamClampOff)&1023]
				gGot := streamClampTab[uint(((yy+guv)>>16)+streamClampOff)&1023]
				bGot := streamClampTab[uint(((yy+bu)>>16)+streamClampOff)&1023]
				rWant := clampUint8((yy + rv) >> 16)
				gWant := clampUint8((yy + guv) >> 16)
				bWant := clampUint8((yy + bu) >> 16)
				if rGot != rWant || gGot != gWant || bGot != bWant {
					t.Fatalf("yuv=(%d,%d,%d): got (%d,%d,%d) want (%d,%d,%d)", y, u, v, rGot, gGot, bGot, rWant, gWant, bWant)
				}
				yo := streamYOffTab[y]
				packed := streamClampR[uint((yo+rv)>>16)&1023] |
					streamClampG[uint((yo+guv)>>16)&1023] |
					streamClampB[uint((yo+bu)>>16)&1023]
				wantPacked := uint32(rWant) | uint32(gWant)<<8 | uint32(bWant)<<16 | 0xFF000000
				if packed != wantPacked {
					t.Fatalf("yuv=(%d,%d,%d): packed %#08x want %#08x", y, u, v, packed, wantPacked)
				}
			}
		}
	}
}

func TestRGBAToNV12Parity(t *testing.T) {
	for _, dim := range [][2]int{{1, 1}, {5, 3}, {14, 6}, {17, 9}, {32, 16}} {
		w, h := dim[0], dim[1]
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for i := range img.Pix {
			img.Pix[i] = byte((i*29 + 13) & 0xFF)
		}
		got := rgbaToNV12(img)
		cw, ch := (w+1)/2, (h+1)/2
		for y := range h {
			for x := range w {
				o := y*img.Stride + x*4
				r, g, b := int32(img.Pix[o]), int32(img.Pix[o+1]), int32(img.Pix[o+2])
				wantY := byte((11966*r+40255*g+4064*b+32768)>>16 + 16)
				if got.Data[y*got.Stride+x] != wantY {
					t.Fatalf("%dx%d Y(%d,%d) = %d want %d", w, h, x, y, got.Data[y*got.Stride+x], wantY)
				}
			}
		}
		for cy := range ch {
			for cx := range cw {
				var sr, sg, sb int32
				for dy := range 2 {
					py := min(cy*2+dy, h-1)
					for dx := range 2 {
						px := min(cx*2+dx, w-1)
						o := py*img.Stride + px*4
						sr += int32(img.Pix[o])
						sg += int32(img.Pix[o+1])
						sb += int32(img.Pix[o+2])
					}
				}
				wantU := byte((-1649*sr-5546*sg+7195*sb+32768)>>16 + 128)
				wantV := byte((7195*sr-6535*sg-660*sb+32768)>>16 + 128)
				uo := cy*got.UVStride + cx*2
				if got.UV[uo] != wantU || got.UV[uo+1] != wantV {
					t.Fatalf("%dx%d UV(%d,%d) = (%d,%d) want (%d,%d)", w, h, cx, cy, got.UV[uo], got.UV[uo+1], wantU, wantV)
				}
			}
		}
	}
}
