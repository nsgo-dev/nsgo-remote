//go:build linux && !android

package capture

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/x11/x11test"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// pixelAt returns frame's BGRA pixel at x, y as ARGB.
func pixelAt(t *testing.T, f server.Frame, x, y int) uint32 {
	t.Helper()
	fr := f.(*Frame)
	return binary.LittleEndian.Uint32(fr.Data[y*fr.Stride+x*4:])
}

func TestX11Capture(t *testing.T) {
	for _, shm := range []bool{true, false} {
		name := "GetImage"
		if shm {
			name = "MIT-SHM"
		}
		t.Run(name, func(t *testing.T) {
			s := x11test.New(t)
			s.NoSHM = !shm
			c := &xCapturer{connect: s.Connect}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			f, err := c.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if w, h := f.Size(); w != 1920 || h != 1080 {
				t.Errorf("the first frame is %dx%d", w, h)
			}
			if got, want := pixelAt(t, f, 300, 50), s.Pixel(300, 50); got != want {
				t.Errorf("pixel 300, 50 is %#x, want %#x", got, want)
			}
			if got := s.Segments(); (got > 0) != shm {
				t.Errorf("%d segments are attached", got)
			}
			f.(*Frame).Done()

			// Nothing changed, so no frame comes until the screen does.
			frames := make(chan server.Frame)
			go func() {
				f, err := c.Next(ctx)
				if err != nil {
					t.Error(err)
				}
				frames <- f
			}()
			select {
			case <-frames:
				t.Fatal("a frame came with no damage")
			case <-time.After(100 * time.Millisecond):
			}
			s.Damage()
			f = <-frames
			s.Lock()
			want := s.Pixel(7, 9)
			s.Unlock()
			if got := pixelAt(t, f, 7, 9); got != want {
				t.Errorf("the damaged frame's pixel is %#x, want %#x", got, want)
			}
			f.(*Frame).Done()

			// The output's new mode changes the area taken.
			s.Lock()
			s.Outputs[0].Mode = 0x51
			s.Unlock()
			s.Resize(1280, 720)
			f, err = c.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if w, h := f.Size(); w != 1280 || h != 720 {
				t.Errorf("the frame after the resize is %dx%d", w, h)
			}
			f.(*Frame).Done()
			cancel()
			if _, err := c.Next(ctx); err == nil {
				t.Error("Next took a frame after ctx was done")
			}
		})
	}
}

// TestX11CaptureHeld holds every segment in frames, which makes the next
// frame wait for one to be done.
func TestX11CaptureHeld(t *testing.T) {
	s := x11test.New(t)
	c := &xCapturer{connect: s.Connect}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var held []*Frame
	for range slots {
		f, err := c.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, f.(*Frame))
		s.Damage()
	}
	frames := make(chan server.Frame)
	go func() {
		f, _ := c.Next(ctx)
		frames <- f
	}()
	select {
	case <-frames:
		t.Fatal("a frame came while every segment was held")
	case <-time.After(100 * time.Millisecond):
	}
	held[0].Done()
	f := <-frames
	if f == nil {
		t.Fatal("no frame came once a segment was free")
	}
	if got := s.Segments(); got != slots {
		t.Errorf("%d segments are attached, want %d", got, slots)
	}
}

func TestX11PixelOrder(t *testing.T) {
	s := x11test.New(t)
	conn, err := s.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if rgba, err := pixelOrder(conn); err != nil || rgba {
		t.Errorf("the fake screen's order is rgba %v, %v", rgba, err)
	}
	conn.Screen.RootVisual.RedMask, conn.Screen.RootVisual.BlueMask = 0xFF, 0xFF0000
	if rgba, err := pixelOrder(conn); err != nil || !rgba {
		t.Errorf("a swapped visual's order is rgba %v, %v", rgba, err)
	}
	conn.Screen.RootDepth = 16
	if _, err := pixelOrder(conn); err == nil {
		t.Error("depth 16 was taken")
	}
}
