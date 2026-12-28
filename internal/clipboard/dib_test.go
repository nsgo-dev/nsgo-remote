package clipboard

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"testing"
)

func TestDIBRoundTrip(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	src.Set(0, 0, color.NRGBA{255, 0, 0, 255})
	src.Set(2, 1, color.NRGBA{0, 0, 255, 255})
	src.Set(1, 0, color.NRGBA{0, 255, 0, 0}) // transparent goes over white
	var b bytes.Buffer
	png.Encode(&b, src)
	dib, err := pngToDIB(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	back, err := dibToPNG(dib)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(back))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		x, y int
		want color.NRGBA
	}{
		{0, 0, color.NRGBA{255, 0, 0, 255}},
		{2, 1, color.NRGBA{0, 0, 255, 255}},
		{1, 0, color.NRGBA{255, 255, 255, 255}},
	} {
		if got := color.NRGBAModel.Convert(img.At(c.x, c.y)).(color.NRGBA); got != c.want {
			t.Errorf("(%d,%d) = %v, want %v", c.x, c.y, got, c.want)
		}
	}
}

func TestDIBTopDown24(t *testing.T) {
	// A 2×2 top-down bitmap of 24 bits, rows padded to four bytes.
	dib := make([]byte, 40+2*8)
	le := binary.LittleEndian
	le.PutUint32(dib, 40)
	le.PutUint32(dib[4:], 2)
	le.PutUint32(dib[8:], uint32(0xffffffff-1)) // -2
	le.PutUint16(dib[12:], 1)
	le.PutUint16(dib[14:], 24)
	copy(dib[40:], []byte{0, 0, 255, 0, 255, 0}) // red, green
	back, err := dibToPNG(dib)
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(back))
	if got := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA); got != (color.NRGBA{255, 0, 0, 255}) {
		t.Errorf("top left %v, want red", got)
	}
	if _, err := dibToPNG(dib[:30]); err == nil {
		t.Error("a short bitmap decoded")
	}
}

func TestPNGToDIBParityWithDraw(t *testing.T) {
	const w, h = 16, 16
	// Test both NRGBA and RGBA inputs with every alpha level 0..255.
	nrgba := image.NewNRGBA(image.Rect(0, 0, w, h))
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			a := byte(y*16 + x)
			r := byte((x*17 + 5) & 0xFF)
			g := byte((y*23 + 11) & 0xFF)
			b := byte(((x + y) * 13) & 0xFF)
			nrgba.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
			// Valid premultiplied RGBA pixel.
			pr := byte(uint16(r) * uint16(a) / 255)
			pg := byte(uint16(g) * uint16(a) / 255)
			pb := byte(uint16(b) * uint16(a) / 255)
			rgba.SetRGBA(x, y, color.RGBA{R: pr, G: pg, B: pb, A: a})
		}
	}
	for name, img := range map[string]image.Image{"NRGBA": nrgba, "RGBA": rgba} {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("%s encode: %v", name, err)
		}
		got, err := pngToDIB(buf.Bytes())
		if err != nil {
			t.Fatalf("%s pngToDIB: %v", name, err)
		}
		// Reference implementation via image/draw over white.
		src, err := png.Decode(bytes.NewReader(buf.Bytes()))
		if err != nil {
			t.Fatalf("%s decode: %v", name, err)
		}
		ref := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(ref, ref.Rect, image.NewUniform(color.White), image.Point{}, draw.Src)
		draw.Draw(ref, ref.Rect, src, src.Bounds().Min, draw.Over)
		for y := range h {
			for x := range w {
				so := y*ref.Stride + x*4
				do := 40 + (h-1-y)*w*4 + x*4
				if got[do] != ref.Pix[so+2] || got[do+1] != ref.Pix[so+1] || got[do+2] != ref.Pix[so] || got[do+3] != 0 {
					t.Fatalf("%s (%d,%d): got BGRA=%v want [%d %d %d 0]",
						name, x, y, got[do:do+4], ref.Pix[so+2], ref.Pix[so+1], ref.Pix[so])
				}
			}
		}
	}
}

func TestPNGToDIBDiv255ExactAll(t *testing.T) {
	const div255Recip = uint64(0x80808081)
	for a := uint32(1); a < 255; a++ {
		inv := (255 - a) * 257
		mul := uint64(a*257) * div255Recip
		for c := uint32(0); c < 256; c++ {
			want := (inv + (c*257*a)/255) >> 8
			got := (inv + uint32((uint64(c)*mul)>>39)) >> 8
			if got != want {
				t.Fatalf("a=%d c=%d: got %d want %d", a, c, got, want)
			}
		}
	}
}
