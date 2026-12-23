//go:build linux && !android

package host

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/cursor"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/inject"
	"github.com/nsgo-dev/nsgo-remote/internal/x11"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// x11Test runs the tests that drive the X11 display DISPLAY names: they
// map windows, inject input and change the primary output's mode.
const x11Test = "NSGO_REMOTE_X11"

// xsystem is the X11 display's primary output and its mode before the
// tests, with the journal of the servers the tests start.
type xsystem struct {
	system
}

func x11Display(t *testing.T) *xsystem {
	if os.Getenv(x11Test) == "" || os.Getenv("DISPLAY") == "" {
		t.Skipf("set %s=1 and DISPLAY to map windows, inject input and change display modes on an X11 display", x11Test)
	}
	// The servers the tests start take the X11 display before any Wayland
	// compositor this machine runs.
	t.Setenv("XDG_SESSION_TYPE", "x11")
	modes, err := display.NewX11()
	if err != nil {
		t.Fatal(err)
	}
	s := &xsystem{system{modes: modes, home: t.TempDir()}}
	s.journal = filepath.Join(s.home, "nsgo-remote", "display-journal.json")
	s.id, s.before = s.main(t)
	t.Cleanup(func() {
		if _, m := s.main(t); m != s.before {
			t.Errorf("the tests left the output at %+v; setting %+v back", m, s.before)
			s.modes.Set(s.id, s.before)
		}
	})
	return s
}

// following waits for the output to take a mode of the view's size.
func (s *xsystem) following(t *testing.T, view display.Mode) {
	t.Helper()
	waitFor(t, fmt.Sprintf("the output to follow %dx%d", view.Width, view.Height), func() bool {
		m := s.mode(t)
		return m.Width == view.Width && m.Height == view.Height
	})
}

var (
	xViewSmall  = display.Mode{Width: 1280, Height: 720, Scale: 1}
	xViewMiddle = display.Mode{Width: 1600, Height: 900, Scale: 1}
)

func TestX11FollowAndEnd(t *testing.T) {
	s := x11Display(t)
	cmd, stream := s.serve(t)
	c := s.connect(t, stream, xViewSmall)
	s.following(t, xViewSmall)
	if !exists(s.journal) {
		t.Fatal("the output changed without a journal")
	}
	c.Resize(xViewMiddle.Width, xViewMiddle.Height, xViewMiddle.Scale)
	s.following(t, xViewMiddle)
	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.restored(t)
}

func TestX11RestoreAfterBrokenStream(t *testing.T) {
	s := x11Display(t)
	cmd, stream := s.serve(t)
	s.connect(t, stream, xViewSmall)
	s.following(t, xViewSmall)
	stream.Close()
	cmd.Wait()
	s.restored(t)
}

func TestX11RestoreAfterKill(t *testing.T) {
	s := x11Display(t)
	cmd, stream := s.serve(t)
	s.connect(t, stream, xViewSmall)
	s.following(t, xViewSmall)
	cmd.Process.Kill()
	cmd.Wait()
	if !exists(s.journal) {
		t.Fatal("the killed server left no journal")
	}
	if m := s.mode(t); m.Width != xViewSmall.Width {
		t.Fatalf("after the kill the output is %+v, want it still following", m)
	}
	_, stream = s.serve(t)
	s.restored(t)
	stream.Close()
}

// xWindow is a window of a color of its own, override-redirect so no
// window manager moves it, which records the input events it takes.
type xWindow struct {
	conn *x11.Conn
	id   uint32
	area x11.Area

	mu     sync.Mutex
	events []xInput
}

type xInput struct {
	typ, detail byte
	x, y        int
}

const swatchPixel = uint32(200)<<16 | 40<<8 | 120

// mapWindow maps a window of pixel over area of the screen.
func mapWindow(t *testing.T, a x11.Area, pixel uint32) *xWindow {
	t.Helper()
	conn, err := x11.Connect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	w := &xWindow{conn: conn, id: conn.NewID(), area: a}
	conn.OnEvent(func(e x11.Event) {
		switch e.Type {
		case x11.KeyPress, x11.KeyRelease, x11.ButtonPress, x11.ButtonRelease, x11.MotionNotify:
			if e.Uint32(12) == w.id {
				w.mu.Lock()
				w.events = append(w.events, xInput{e.Type, e.Uint8(1), int(int16(e.Uint16(24))), int(int16(e.Uint16(26)))})
				w.mu.Unlock()
			}
		}
	})
	const (
		cwBackPixel  = 1 << 1
		inputMask    = 1 | 2 | 4 | 8 | 1<<6 // keys, buttons and motion
		opMapWindow  = 8
		opInputFocus = 42
	)
	if err := conn.Check(1, 0, x11.Body(w.id, conn.Screen.Root, int16(a.X), int16(a.Y), uint16(a.Width), uint16(a.Height),
		uint16(0), uint16(1), uint32(0), uint32(cwBackPixel|1<<9|1<<11), pixel, uint32(1), uint32(inputMask))); err != nil {
		t.Fatal(err)
	}
	if err := conn.Check(opMapWindow, 0, x11.Body(w.id)); err != nil {
		t.Fatal(err)
	}
	if err := conn.Check(opInputFocus, 2, x11.Body(w.id, uint32(0))); err != nil {
		t.Fatal(err)
	}
	return w
}

// paint fills the window with pixel.
func (w *xWindow) paint(t *testing.T, pixel uint32) {
	t.Helper()
	const opClearArea = 61
	if err := w.conn.Check(2, 0, x11.Body(w.id, uint32(1<<1), pixel)); err != nil {
		t.Fatal(err)
	}
	if err := w.conn.Check(opClearArea, 0, x11.Body(w.id, int16(0), int16(0), uint16(0), uint16(0))); err != nil {
		t.Fatal(err)
	}
}

// took waits for the window to have taken want, in order among its events.
func (w *xWindow) took(t *testing.T, want ...xInput) {
	t.Helper()
	var got []xInput
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		w.mu.Lock()
		got = slices.Clone(w.events)
		w.mu.Unlock()
		i := 0
		for _, e := range got {
			if i < len(want) && e == want[i] {
				i++
			}
		}
		if i == len(want) {
			w.mu.Lock()
			w.events = nil
			w.mu.Unlock()
			return
		}
	}
	t.Fatalf("the window took %v, want %v among them", got, want)
}

// keys returns the window's key presses.
func (w *xWindow) keys() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	var codes []byte
	for _, e := range w.events {
		if e.typ == x11.KeyPress {
			codes = append(codes, e.detail)
		}
	}
	return codes
}

func primaryArea(t *testing.T) x11.Area {
	t.Helper()
	conn, err := x11.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	a, err := conn.PrimaryArea()
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestX11Input(t *testing.T) {
	x11Display(t)
	a := primaryArea(t)
	w := mapWindow(t, a, swatchPixel)
	inj, err := inject.NewX11()
	if err != nil {
		t.Fatal(err)
	}
	inj.Pointer(100, 200, 0)
	inj.Pointer(100, 200, server.Buttons(1))
	inj.Pointer(100, 200, 0)
	w.took(t, xInput{x11.MotionNotify, 0, 100, 200}, xInput{x11.ButtonPress, 1, 100, 200}, xInput{x11.ButtonRelease, 1, 100, 200})

	// Relative motion moves as a mouse does, perhaps accelerated.
	inj.(server.PointerDeltaInjector).PointerDelta(3, 2, 0)
	waitFor(t, "relative motion", func() bool {
		x, y, _, err := w.conn.Pointer()
		return err == nil && x > a.X+100 && y > a.Y+200
	})
	inj.Pointer(103, 202, 0)
	w.took(t, xInput{x11.MotionNotify, 0, 103, 202})

	inj.Wheel(0, 120)
	inj.Wheel(0, -120)
	w.took(t, xInput{x11.ButtonPress, 4, 103, 202}, xInput{x11.ButtonPress, 5, 103, 202})

	inj.Key(inject.KeyA, true)
	inj.Key(inject.KeyA, false)
	w.took(t, xInput{x11.KeyPress, 38, 103, 202}, xInput{x11.KeyRelease, 38, 103, 202})

	// Text maps its characters onto spare key codes while it types them.
	text := "é€😀"
	inj.Text(text)
	waitFor(t, "the text's key presses", func() bool { return len(w.keys()) == 3 })
	codes := w.keys()
	setup := w.conn.Setup()
	per, syms, err := w.conn.KeyboardMapping(int(setup.MinKeycode), int(setup.MaxKeycode-setup.MinKeycode)+1)
	if err != nil {
		t.Fatal(err)
	}
	var typed []uint32
	for _, code := range codes {
		typed = append(typed, syms[(int(code)-int(setup.MinKeycode))*per])
	}
	if want := []uint32{0xE9, 0x10020AC, 0x101F600}; !slices.Equal(typed, want) {
		t.Errorf("text typed keysyms %#x on key codes %v, want %#x", typed, codes, want)
	}
	time.Sleep(1500 * time.Millisecond)
	_, after, err := w.conn.KeyboardMapping(int(setup.MinKeycode), int(setup.MaxKeycode-setup.MinKeycode)+1)
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range codes {
		if sym := after[(int(code)-int(setup.MinKeycode))*per]; sym == typed[slices.Index(codes, code)] {
			t.Errorf("key code %d still types %#x after the text", code, sym)
		}
	}
	w.mu.Lock()
	w.events = nil
	w.mu.Unlock()

	// A session ending with keys and buttons held lets go of them.
	inj.Key(inject.KeyLeftShift, true)
	inj.Pointer(50, 60, server.Buttons(1))
	inj.(server.ReleaseInjector).ReleaseAll()
	w.took(t, xInput{x11.KeyPress, 50, 103, 202}, xInput{x11.ButtonPress, 1, 50, 60},
		xInput{x11.ButtonRelease, 1, 50, 60}, xInput{x11.KeyRelease, 50, 50, 60})
}

// TestX11CaptureAndCursor takes the screen as a window shows and changes,
// and the cursor as the pointer moves.
func TestX11CaptureAndCursor(t *testing.T) {
	x11Display(t)
	a := primaryArea(t)
	box := x11.Area{X: a.X + 200, Y: a.Y + 100, Width: 400, Height: 300}
	w := mapWindow(t, box, swatchPixel)
	w.conn.Sync()
	cap, err := capture.NewX11()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pixel := func(f server.Frame) uint32 {
		fr := f.(*capture.Frame)
		defer fr.Done()
		if fr.Width != a.Width&^1 || fr.Height != a.Height&^1 {
			t.Errorf("the frame is %dx%d, want the primary area's %dx%d", fr.Width, fr.Height, a.Width, a.Height)
		}
		return binary.LittleEndian.Uint32(fr.Data[(box.Y-a.Y+150)*fr.Stride+(box.X-a.X+200)*4:]) & 0xFFFFFF
	}
	// The screen may still be drawing the window as the first frame comes.
	for deadline := time.Now().Add(5 * time.Second); ; {
		f, err := cap.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := pixel(f); got == swatchPixel {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the window's middle is %#06x, want %#06x", got, swatchPixel)
		}
	}
	// A still screen sends nothing until it changes.
	frames := make(chan server.Frame, 1)
	go func() {
		f, _ := cap.Next(ctx)
		frames <- f
	}()
	select {
	case <-frames:
		t.Fatal("a frame came from a still screen")
	case <-time.After(300 * time.Millisecond):
	}
	const green = 0x30C050
	w.paint(t, green)
	if f := <-frames; f == nil {
		t.Fatal("no frame came after the window changed")
	} else if got := pixel(f); got != green {
		// The change may come in more than one frame.
		f, err := cap.Next(ctx)
		if err != nil || pixel(f) != green {
			t.Errorf("after the change the window's middle is %#06x, want %#06x", got, green)
		}
	}

	cur, err := cursor.NewX11()
	if err != nil {
		t.Fatal(err)
	}
	st, err := cur.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Shape == nil || st.Shape.Width <= 0 || len(st.Shape.Pixels) != st.Shape.Width*st.Shape.Height*4 {
		t.Fatalf("the cursor's first state is %+v", st)
	}
	t.Logf("cursor %dx%d hot (%d,%d) at (%d,%d) visible %v", st.Shape.Width, st.Shape.Height, st.Shape.HotX, st.Shape.HotY, st.X, st.Y, st.Visible)
	inj, err := inject.NewX11()
	if err != nil {
		t.Fatal(err)
	}
	inj.Pointer(321, 123, 0)
	for {
		st, err := cur.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.X == 321 && st.Y == 123 {
			if !st.Visible {
				t.Error("the cursor over the area is hidden")
			}
			break
		}
	}
	cancel()
	cap.Next(ctx)
	cur.Next(ctx)
}

// TestX11StreamAndCursor streams the display to a client that decodes it,
// with the cursor apart, and goes on through a change of the output's mode
// it follows, which the session's end restores.
func TestX11StreamAndCursor(t *testing.T) {
	s := x11Display(t)
	a := primaryArea(t)
	box := x11.Area{X: a.X + 300, Y: a.Y + 200, Width: 500, Height: 400}
	mapWindow(t, box, swatchPixel)
	cmd, stream := childEnv(t, "XDG_STATE_HOME="+s.home, childReal+"=1")
	p := &streamPresenter{sample: image.Pt(box.X-a.X+250, box.Y-a.Y+200)}
	c, err := client.Connect(stream, client.Config{
		Decoders: realDecoders{}, Presenter: p,
		Width: s.before.Width, Height: s.before.Height, Scale: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	px, py := box.X-a.X+100, box.Y-a.Y+80
	c.Pointer(px, py, 0)
	waitFor(t, "the cursor's shape and position", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.posX == px && p.posY == py && p.posVis && p.shape != nil
	})
	waitFor(t, "the window in the picture", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return nearSwatch(p.sampled)
	})
	p.mu.Lock()
	pw, ph, sampled := p.lastW, p.lastH, p.sampled
	p.mu.Unlock()
	if pw != s.before.Width&^1 || ph != s.before.Height&^1 {
		t.Errorf("the picture is %dx%d, want %dx%d", pw, ph, s.before.Width&^1, s.before.Height&^1)
	}
	t.Logf("picture %dx%d, swatch %v", pw, ph, sampled)

	c.Resize(xViewSmall.Width, xViewSmall.Height, xViewSmall.Scale)
	s.following(t, xViewSmall)
	waitFor(t, "a picture of the new mode", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.lastW == xViewSmall.Width && p.lastH == xViewSmall.Height
	})
	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.restored(t)
}
