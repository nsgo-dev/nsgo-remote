package cursor

import "testing"

func BenchmarkStraightRGBA_64x64(b *testing.B) {
	const w, h = 64, 64
	data := make([]byte, w*h*4)
	for y := range h {
		for x := range w {
			i := (y*w + x) * 4
			if x < 24 && y < 32 {
				if x == 23 || y == 31 {
					data[i], data[i+1], data[i+2], data[i+3] = 64, 80, 100, 128
				} else {
					data[i], data[i+1], data[i+2], data[i+3] = 255, 255, 255, 255
				}
			}
		}
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out, _ := StraightRGBA(data, w, h, w*4, true, true)
		if len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkPaintedCursorAt_64x64(b *testing.B) {
	const sw, sh = 1920, 1080
	without := make([]byte, sw*sh*4)
	with := make([]byte, sw*sh*4)
	for y := 400; y < 432; y++ {
		for x := 500; x < 524; x++ {
			i := (y*sw + x) * 4
			with[i], with[i+1], with[i+2], with[i+3] = 255, 255, 255, 255
		}
	}
	p := painted{with: with, without: without, width: sw, height: sh, stride: sw * 4, bgra: true}
	b.SetBytes(64 * 64 * 4)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out, ok := p.cursorAt(500, 400, 64, 64)
		if !ok || len(out) == 0 {
			b.Fatal("missing cursor")
		}
	}
}
