package cursor

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/oneo-me/nsgo-remote/internal/macos"
)

func TestPremulBGRAToStraightRGBA(t *testing.T) {
	// 2x2 cursor with 4 bytes of row padding (rowBytes = 12).
	src := []byte{
		// row 0: transparent, opaque blue (BGRA: 255,0,0,255)
		0, 0, 0, 0, 255, 0, 0, 255, 99, 99, 99, 99,
		// row 1: 50% red (premul BGRA: 0,0,128,128), opaque green (BGRA: 0,255,0,255)
		0, 0, 128, 128, 0, 255, 0, 255, 88, 88, 88, 88,
	}
	got := premulBGRAToStraightRGBA(src, 2, 2, 12)
	want := []byte{
		0, 0, 0, 0, 0, 0, 255, 255,
		255, 0, 0, 128, 0, 255, 0, 255,
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("premulBGRAToStraightRGBA = %v, want %v", got, want)
	}
}

func TestPointToPixel(t *testing.T) {
	bounds := macos.Rect{Origin: macos.Point{X: 0, Y: 0}}
	bounds.Size.Width = 1512
	bounds.Size.Height = 982

	x, y, inside := pointToPixel(macos.Point{X: 756, Y: 491}, bounds, 3024, 1964)
	if !inside || x != 1512 || y != 982 {
		t.Fatalf("center = (%d,%d,%v), want (1512,982,true)", x, y, inside)
	}

	x, y, inside = pointToPixel(macos.Point{X: -10, Y: 2000}, bounds, 3024, 1964)
	if inside || x != 0 || y != 1963 {
		t.Fatalf("outside = (%d,%d,%v), want (0,1963,false)", x, y, inside)
	}
}

func TestMacOSCursor(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_MACOS") == "" {
		t.Skip("set NSGO_REMOTE_MACOS=1 to read the real macOS cursor")
	}
	cur, err := New()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	st, err := cur.Next(ctx)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if st.Shape == nil || st.Shape.Width <= 0 || st.Shape.Height <= 0 {
		t.Fatalf("initial cursor has no shape: %+v", st)
	}
	if want := st.Shape.Width * st.Shape.Height * 4; len(st.Shape.Pixels) != want {
		t.Fatalf("shape pixels = %d bytes, want %d", len(st.Shape.Pixels), want)
	}
	t.Logf("cursor at (%d,%d) visible=%v shape=%dx%d hot=(%d,%d)",
		st.X, st.Y, st.Visible, st.Shape.Width, st.Shape.Height, st.Shape.HotX, st.Shape.HotY)
}
