package capture

import (
	"context"
	"image"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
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

func BenchmarkSwapRB_1080p(b *testing.B) {
	const w, h = 1920, 1080
	data := make([]byte, w*h*4)
	for i := range data {
		data[i] = byte(i)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		SwapRB(data, w, h, w*4)
	}
}

func BenchmarkFlipRows_1080p(b *testing.B) {
	const w, h = 1920, 1080
	data := make([]byte, w*h*4)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		flipRows(data, h, w*4)
	}
}

func BenchmarkDrawFrame_NV12_Scaled_1080pTo720p(b *testing.B) {
	const sw, sh, dw, dh = 1920, 1080, 1280, 720
	src := codec.Frame{Format: codec.NV12, Width: sw, Height: sh, Stride: sw, UVStride: sw, Data: make([]byte, sw*sh), UV: make([]byte, sw*sh/2)}
	dst := codec.Frame{Format: codec.NV12, Width: dw, Height: dh, Stride: dw, UVStride: dw, Data: make([]byte, dw*dh), UV: make([]byte, dw*dh/2)}
	r := image.Rect(0, 0, dw, dh)
	b.SetBytes(int64(dw * dh * 3 / 2))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		drawFrame(&dst, src, r)
	}
}

func BenchmarkDrawFrame_BGRAtoNV12_Scaled_1080pTo720p(b *testing.B) {
	const sw, sh, dw, dh = 1920, 1080, 1280, 720
	src := codec.Frame{Format: codec.BGRA, Width: sw, Height: sh, Stride: sw * 4, Data: make([]byte, sw*sh*4)}
	dst := codec.Frame{Format: codec.NV12, Width: dw, Height: dh, Stride: dw, UVStride: dw, Data: make([]byte, dw*dh), UV: make([]byte, dw*dh/2)}
	for i := range src.Data {
		src.Data[i] = byte(i)
	}
	r := image.Rect(0, 0, dw, dh)
	b.SetBytes(int64(dw * dh * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		drawFrame(&dst, src, r)
	}
}

func BenchmarkDrawFrame_NV12toBGRA_Scaled_1080pTo720p(b *testing.B) {
	const sw, sh, dw, dh = 1920, 1080, 1280, 720
	src := codec.Frame{Format: codec.NV12, Width: sw, Height: sh, Stride: sw, UVStride: sw, Data: make([]byte, sw*sh), UV: make([]byte, sw*sh/2)}
	dst := codec.Frame{Format: codec.BGRA, Width: dw, Height: dh, Stride: dw * 4, Data: make([]byte, dw*dh*4)}
	for i := range src.Data {
		src.Data[i] = byte(16 + i%220)
	}
	for i := range src.UV {
		src.UV[i] = 128
	}
	r := image.Rect(0, 0, dw, dh)
	b.SetBytes(int64(len(dst.Data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		drawFrame(&dst, src, r)
	}
}

type noopCapturer struct{ f *Frame }

func (c *noopCapturer) Next(ctx context.Context) (server.Frame, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.f, nil
}

func BenchmarkShown_Next(b *testing.B) {
	list := []display.Info{{ID: "a", Primary: true, Bounds: display.Rect{W: 1920, H: 1080}, Width: 1920, Height: 1080}}
	sel := display.NewSelector(func() ([]display.Info, error) { return list, nil })
	f := NewFrame(codec.Frame{Format: codec.NV12, Width: 16, Height: 16}, time.Now(), nil)
	shown := NewShown(sel, func(string, bool) (server.Capturer, error) {
		return &noopCapturer{f: f}, nil
	})
	ctx := context.Background()
	if _, err := shown.Next(ctx); err != nil {
		b.Fatal(err)
	}
	defer shown.close()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := shown.Next(ctx); err != nil {
			b.Fatal(err)
		}
	}
}
