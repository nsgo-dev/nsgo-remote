package client

import (
	"image"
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
