package clipboard

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func makeBenchDIB(w, h int) []byte {
	stride := w * 4
	out := make([]byte, 40+stride*h)
	le := binary.LittleEndian
	le.PutUint32(out[0:], 40)
	le.PutUint32(out[4:], uint32(w))
	le.PutUint32(out[8:], uint32(h))
	le.PutUint16(out[12:], 1)
	le.PutUint16(out[14:], 32)
	le.PutUint32(out[20:], uint32(stride*h))
	for y := range h {
		row := out[40+y*stride:]
		for x := range w {
			o := x * 4
			row[o] = byte(x)
			row[o+1] = byte(y)
			row[o+2] = byte(x + y)
			row[o+3] = 255
		}
	}
	return out
}

func BenchmarkDIBToPNG_640x480(b *testing.B) {
	dib := makeBenchDIB(640, 480)
	b.SetBytes(640 * 480 * 4)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out, err := dibToPNG(dib)
		if err != nil || len(out) == 0 {
			b.Fatal(err)
		}
	}
}

func BenchmarkPNGToDIB_640x480(b *testing.B) {
	const w, h = 640, 480
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{R: byte(x), G: byte(y), B: byte(x + y), A: 200})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		b.Fatal(err)
	}
	data := buf.Bytes()
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out, err := pngToDIB(data)
		if err != nil || len(out) == 0 {
			b.Fatal(err)
		}
	}
}
