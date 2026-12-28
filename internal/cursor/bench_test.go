package cursor

import (
	"context"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/server"
)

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

type noopCursor struct{ st server.CursorState }

func (c *noopCursor) Next(ctx context.Context) (server.CursorState, error) {
	if err := ctx.Err(); err != nil {
		return server.CursorState{}, err
	}
	return c.st, nil
}

func BenchmarkShown_Next(b *testing.B) {
	list := []display.Info{{ID: "a", Primary: true, Bounds: display.Rect{W: 1920, H: 1080}, Width: 1920, Height: 1080}}
	sel := display.NewSelector(func() ([]display.Info, error) { return list, nil })
	shown := NewShown(sel, func(string, bool) (server.Cursor, error) {
		return &noopCursor{st: server.CursorState{X: 100, Y: 200, Visible: true}}, nil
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
