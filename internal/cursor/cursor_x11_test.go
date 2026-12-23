//go:build linux && !android

package cursor

import (
	"context"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/x11/x11test"
	"github.com/nsgo-dev/nsgo-remote/server"
)

func TestX11Cursor(t *testing.T) {
	s := x11test.New(t)
	s.PointerX, s.PointerY = 10, 20
	c := &xCursor{connect: s.Connect}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	next := func() server.CursorState {
		t.Helper()
		st, err := c.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := next()
	if st.Shape == nil || st.X != 10 || st.Y != 20 || !st.Visible {
		t.Fatalf("the first state is %+v", st)
	}
	sh := st.Shape
	want := []byte{0, 0, 0, 255, 255, 255, 255, 255, 0, 0, 0, 0, 255, 0, 0, 128}
	if sh.Width != 2 || sh.Height != 2 || sh.HotX != 1 || sh.HotY != 1 || string(sh.Pixels) != string(want) {
		t.Errorf("the shape is %+v", *sh)
	}

	s.Lock()
	s.PointerX = 30
	s.Unlock()
	if st := next(); st.Shape != nil || st.X != 30 || st.Y != 20 || !st.Visible {
		t.Errorf("after a move the state is %+v", st)
	}

	// A cursor whose pixels all are clear, as a game sets, is hidden.
	s.SetCursor(x11test.Cursor{Width: 1, Height: 1, Pixels: []uint32{0}})
	if st := next(); st.Shape == nil || st.Visible {
		t.Errorf("with a clear cursor the state is %+v", st)
	}
	s.SetCursor(x11test.Cursor{Width: 1, Height: 1, Pixels: []uint32{0xFFFFFFFF}})
	if st := next(); st.Shape == nil || !st.Visible {
		t.Errorf("with a cursor again the state is %+v", st)
	}

	// Off the primary area, the cursor is hidden.
	s.Lock()
	s.PointerX = 2000
	s.Unlock()
	if st := next(); st.Visible || st.X != 2000 {
		t.Errorf("off the area the state is %+v", st)
	}
}
