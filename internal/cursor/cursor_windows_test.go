package cursor

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"
)

func TestColorToRGBA(t *testing.T) {
	mask := []byte{0, 0, 0, 0, 255, 255, 255, 255}
	// Pixels with alpha keep it, whatever the mask.
	got := colorToRGBA([]byte{1, 2, 3, 128, 4, 5, 6, 0}, mask)
	if want := []byte{3, 2, 1, 128, 6, 5, 4, 0}; !bytes.Equal(got, want) {
		t.Errorf("with alpha: %v, want %v", got, want)
	}
	// Pixels without alpha take it from the mask.
	got = colorToRGBA([]byte{1, 2, 3, 0, 4, 5, 6, 0}, mask)
	if want := []byte{3, 2, 1, 255, 6, 5, 4, 0}; !bytes.Equal(got, want) {
		t.Errorf("from the mask: %v, want %v", got, want)
	}
}

func TestMonoToRGBA(t *testing.T) {
	black, white := []byte{0, 0, 0, 0}, []byte{255, 255, 255, 255}
	join := func(px ...[]byte) []byte { return bytes.Join(px, nil) }
	got := monoToRGBA(join(white, black, black, white), join(black, black, white, white))
	want := join([]byte{0, 0, 0, 0}, []byte{0, 0, 0, 255}, []byte{255, 255, 255, 255}, []byte{0, 0, 0, 255})
	if !bytes.Equal(got, want) {
		t.Errorf("monoToRGBA = %v, want %v", got, want)
	}
}

func TestWindowsCursor(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_WINDOWS") == "" {
		t.Skip("set NSGO_REMOTE_WINDOWS=1 to read this PC's cursor")
	}
	cur, err := New()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st, err := cur.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Shape == nil || len(st.Shape.Pixels) != st.Shape.Width*st.Shape.Height*4 {
		t.Fatalf("the first state has no shape: %+v", st)
	}
	opaque := 0
	for i := 3; i < len(st.Shape.Pixels); i += 4 {
		if st.Shape.Pixels[i] != 0 {
			opaque++
		}
	}
	if opaque == 0 {
		t.Error("the cursor's shape is all transparent")
	}
	t.Logf("cursor at (%d,%d) visible %v, %dx%d hot (%d,%d), %d pixels shown",
		st.X, st.Y, st.Visible, st.Shape.Width, st.Shape.Height, st.Shape.HotX, st.Shape.HotY, opaque)
}
