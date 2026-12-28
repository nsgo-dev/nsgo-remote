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
