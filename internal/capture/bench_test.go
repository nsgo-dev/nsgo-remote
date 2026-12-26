package capture

import (
	"image"
	"testing"

	"github.com/nsgo-dev/nsgo-media/codec"
)

func BenchmarkDrawFrame_BGRA_1to1_1080p(b *testing.B) {
	const w, h = 1920, 1080
	src := codec.Frame{Format: codec.BGRA, Width: w, Height: h, Stride: w * 4, Data: make([]byte, w*h*4)}
	dst := codec.Frame{Format: codec.BGRA, Width: w, Height: h, Stride: w * 4, Data: make([]byte, w*h*4)}
	r := image.Rect(0, 0, w, h)
	b.SetBytes(int64(len(src.Data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		drawFrame(&dst, src, r)
	}
}

func BenchmarkDrawFrame_BGRA_Scaled_1080pTo720p(b *testing.B) {
	const sw, sh, dw, dh = 1920, 1080, 1280, 720
	src := codec.Frame{Format: codec.BGRA, Width: sw, Height: sh, Stride: sw * 4, Data: make([]byte, sw*sh*4)}
	dst := codec.Frame{Format: codec.BGRA, Width: dw, Height: dh, Stride: dw * 4, Data: make([]byte, dw*dh*4)}
	r := image.Rect(0, 0, dw, dh)
	b.SetBytes(int64(dw * dh * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		drawFrame(&dst, src, r)
	}
}

func BenchmarkDrawFrame_NV12_1to1_1080p(b *testing.B) {
	const w, h = 1920, 1080
	src := codec.Frame{Format: codec.NV12, Width: w, Height: h, Stride: w, UVStride: w, Data: make([]byte, w*h), UV: make([]byte, w*h/2)}
	dst := codec.Frame{Format: codec.NV12, Width: w, Height: h, Stride: w, UVStride: w, Data: make([]byte, w*h), UV: make([]byte, w*h/2)}
	r := image.Rect(0, 0, w, h)
	b.SetBytes(int64(w * h * 3 / 2))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		drawFrame(&dst, src, r)
	}
}

func BenchmarkDrawFrame_BGRAtoNV12_1080p(b *testing.B) {
	const w, h = 1920, 1080
	src := codec.Frame{Format: codec.BGRA, Width: w, Height: h, Stride: w * 4, Data: make([]byte, w*h*4)}
	dst := codec.Frame{Format: codec.NV12, Width: w, Height: h, Stride: w, UVStride: w, Data: make([]byte, w*h), UV: make([]byte, w*h/2)}
	for i := range src.Data {
		src.Data[i] = byte(i)
	}
	r := image.Rect(0, 0, w, h)
	b.SetBytes(int64(len(src.Data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		drawFrame(&dst, src, r)
	}
}

func BenchmarkDrawFrame_NV12toBGRA_1080p(b *testing.B) {
	const w, h = 1920, 1080
	src := codec.Frame{Format: codec.NV12, Width: w, Height: h, Stride: w, UVStride: w, Data: make([]byte, w*h), UV: make([]byte, w*h/2)}
	dst := codec.Frame{Format: codec.BGRA, Width: w, Height: h, Stride: w * 4, Data: make([]byte, w*h*4)}
	for i := range src.Data {
		src.Data[i] = byte(16 + i%220)
	}
	for i := range src.UV {
		src.UV[i] = 128
	}
	r := image.Rect(0, 0, w, h)
	b.SetBytes(int64(len(dst.Data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		drawFrame(&dst, src, r)
	}
}
