package cursor

import (
	"bytes"
	"testing"
)

func TestStraightRGBA(t *testing.T) {
	// BGRA rows: a clear pixel, half-transparent red premultiplied, and
	// opaque blue; then a stride's padding.
	data := []byte{0, 0, 0, 0, 0, 0, 128, 128, 255, 0, 0, 255, 7}
	got, shows := StraightRGBA(data, 3, 1, 13, true, true)
	want := []byte{0, 0, 0, 0, 255, 0, 0, 128, 0, 0, 255, 255}
	if !bytes.Equal(got, want) || !shows {
		t.Errorf("got %v, %v, want %v showing", got, shows, want)
	}
	if _, shows := StraightRGBA([]byte{9, 9, 9, 0}, 1, 1, 4, false, true); shows {
		t.Error("a clear image shows")
	}
	if got, shows := StraightRGBA([]byte{1, 2, 3, 0}, 1, 1, 4, false, false); !shows || !bytes.Equal(got, []byte{1, 2, 3, 255}) {
		t.Errorf("an image without alpha is %v, %v, want opaque", got, shows)
	}
}

func TestPaintedCursorAt(t *testing.T) {
	// A 4×3 screen in BGRA whose painted copy differs at (1,1) and (3,2).
	const w, h, stride = 4, 3, 16
	without := make([]byte, stride*h)
	with := bytes.Clone(without)
	set := func(x, y int, b, g, r byte) { copy(with[y*stride+x*4:], []byte{b, g, r, 255}) }
	set(1, 1, 10, 20, 30)
	set(3, 2, 40, 50, 60)
	p := painted{with: with, without: without, width: w, height: h, stride: stride, bgra: true}

	// A 3×2 box at (1,1) overhangs the screen's right edge.
	got, shows := p.cursorAt(1, 1, 3, 2)
	want := make([]byte, 3*2*4)
	copy(want[0:], []byte{30, 20, 10, 255})
	copy(want[(1*3+2)*4:], []byte{60, 50, 40, 255})
	if !bytes.Equal(got, want) || !shows {
		t.Errorf("cursorAt = %v, %v, want %v", got, shows, want)
	}
	if _, shows := p.cursorAt(-2, 0, 2, 1); shows {
		t.Error("a box off the screen shows")
	}

	// Rows counted from the bottom put (1,1) at (1,1) still and (3,2) at (3,0).
	p.yInvert = true
	got, _ = p.cursorAt(3, 0, 1, 1)
	if !bytes.Equal(got, []byte{60, 50, 40, 255}) {
		t.Errorf("an inverted picture's pixel is %v", got)
	}
}

func TestUnpremultiplyExactAll(t *testing.T) {
	for a := 1; a < 255; a++ {
		for c := 0; c < 256; c++ {
			want := byte(min(255, (c*255+a/2)/a))
			got := unpremultiply(byte(c), byte(a))
			if got != want {
				t.Fatalf("unpremultiply(c=%d, a=%d) = %d, want %d", c, a, got, want)
			}
		}
	}
}

func TestStraightRGBAAndPaintedParity(t *testing.T) {
	// Exercise 16-byte, 8-byte, and 4-byte paths across BGRA/RGBA and mixed
	// transparent/opaque/semi-transparent alpha spans.
	for _, bgra := range []bool{true, false} {
		for _, w := range []int{1, 3, 5, 8, 17, 32} {
			h := 4
			stride := w*4 + 4
			data := make([]byte, stride*h)
			for y := range h {
				for x := range w {
					o := y*stride + x*4
					var a byte
					switch (x + y*3) % 7 {
					case 0, 1:
						a = 0
					case 2, 3, 4:
						a = 255
					default:
						a = byte(40 + (x*19)%200)
					}
					data[o] = byte(int(a) * ((x*13 + 7) % 256) / 255)
					data[o+1] = byte(int(a) * ((x*29 + 11) % 256) / 255)
					data[o+2] = byte(int(a) * ((y*47 + 3) % 256) / 255)
					data[o+3] = a
				}
			}
			got, shows := StraightRGBA(data, w, h, stride, bgra, true)
			want := make([]byte, w*h*4)
			wantShows := false
			for y := range h {
				for x := range w {
					so := y*stride + x*4
					do := (y*w + x) * 4
					a := data[so+3]
					if a == 0 {
						continue
					}
					wantShows = true
					c0, c1, c2 := data[so], data[so+1], data[so+2]
					if bgra {
						c0, c2 = c2, c0
					}
					if a == 255 {
						want[do], want[do+1], want[do+2], want[do+3] = c0, c1, c2, 255
					} else {
						want[do] = unpremultiply(c0, a)
						want[do+1] = unpremultiply(c1, a)
						want[do+2] = unpremultiply(c2, a)
						want[do+3] = a
					}
				}
			}
			if shows != wantShows || !bytes.Equal(got, want) {
				t.Fatalf("StraightRGBA(bgra=%v, w=%d) mismatch: shows=%v want %v", bgra, w, shows, wantShows)
			}

			// Verify painted.cursorAt for both BGRA and RGBA across 16-byte spans.
			with := bytes.Clone(data)
			without := bytes.Clone(data)
			for y := range h {
				for x := range w {
					if (x+y)%5 == 0 {
						o := y*stride + x*4
						with[o] ^= 0x55
					}
				}
			}
			p := painted{with: with, without: without, width: w, height: h, stride: stride, bgra: bgra}
			cGot, cShows := p.cursorAt(0, 0, w, h)
			cWant := make([]byte, w*h*4)
			cWantShows := false
			for y := range h {
				for x := range w {
					so := y*stride + x*4
					do := (y*w + x) * 4
					if with[so] == without[so] && with[so+1] == without[so+1] && with[so+2] == without[so+2] {
						continue
					}
					cWantShows = true
					if bgra {
						cWant[do], cWant[do+1], cWant[do+2], cWant[do+3] = with[so+2], with[so+1], with[so], 255
					} else {
						cWant[do], cWant[do+1], cWant[do+2], cWant[do+3] = with[so], with[so+1], with[so+2], 255
					}
				}
			}
			if cShows != cWantShows || !bytes.Equal(cGot, cWant) {
				t.Fatalf("painted.cursorAt(bgra=%v, w=%d) mismatch", bgra, w)
			}
		}
	}
}
