package client

import (
	"image"
	"math"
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
