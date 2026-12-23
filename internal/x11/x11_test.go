//go:build linux

package x11_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/internal/x11"
	"github.com/nsgo-dev/nsgo-remote/internal/x11/x11test"
)

func connect(t *testing.T, s *x11test.Server) *x11.Conn {
	t.Helper()
	conn, err := s.Connect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestSetup(t *testing.T) {
	conn := connect(t, x11test.New(t))
	sc := conn.Screen
	if sc.Root != x11test.Root || sc.Width != 1920 || sc.Height != 1080 || sc.RootDepth != 24 {
		t.Errorf("screen %+v", sc)
	}
	if v := sc.RootVisual; v.RedMask != 0xFF0000 || v.GreenMask != 0xFF00 || v.BlueMask != 0xFF {
		t.Errorf("root visual %+v", v)
	}
	if bpp := conn.BitsPerPixel(24); bpp != 32 {
		t.Errorf("depth 24 takes %d bits", bpp)
	}
	setup := conn.Setup()
	if setup.Vendor != "x11test" || setup.MinKeycode != 8 || setup.MaxKeycode != 255 {
		t.Errorf("setup %+v", setup)
	}
	// BIG-REQUESTS lengthens requests past 256 KB.
	if conn.MaxRequest() < 1<<20 {
		t.Errorf("the longest request is %d bytes", conn.MaxRequest())
	}
	if a, b := conn.NewID(), conn.NewID(); a == b || a&^0x1FFFFF != b&^0x1FFFFF {
		t.Errorf("IDs %#x and %#x", a, b)
	}
}

func TestAtomsAndProperties(t *testing.T) {
	conn := connect(t, x11test.New(t))
	a, err := conn.Atom("NSGO_TEST")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := conn.Atom("NSGO_TEST"); b != a {
		t.Errorf("the atom interned again is %d, not %d", b, a)
	}
	if name, err := conn.AtomName(a); err != nil || name != "NSGO_TEST" {
		t.Errorf("atom %d is named %q, %v", a, name, err)
	}
	win, err := conn.NewWindow(x11.PropertyChangeMask)
	if err != nil {
		t.Fatal(err)
	}
	// A property over 256 KB needs BIG-REQUESTS.
	big := bytes.Repeat([]byte("0123456789abcdef"), 40000)
	if err := conn.ChangeProperty(win, a, x11.AtomString, 8, big, false); err != nil {
		t.Fatal(err)
	}
	p, err := conn.GetProperty(win, a, true, len(big))
	if err != nil {
		t.Fatal(err)
	}
	if p.Type != x11.AtomString || p.Format != 8 || p.After != 0 || !bytes.Equal(p.Value, big) {
		t.Errorf("the property came back as type %d, format %d, %d bytes with %d after", p.Type, p.Format, len(p.Value), p.After)
	}
	if p, _ := conn.GetProperty(win, a, false, 4); p.Type != 0 {
		t.Errorf("the property read whole with delete stayed")
	}
}

func TestErrors(t *testing.T) {
	conn := connect(t, x11test.New(t))
	var xerr *x11.Error
	if err := conn.Check(200, 7, nil); !errors.As(err, &xerr) || xerr.Code != 1 || xerr.Major != 200 {
		t.Errorf("an unknown request failed with %v", err)
	}
	if _, err := conn.AtomName(9999); !errors.As(err, &xerr) || xerr.Code != 5 {
		t.Errorf("an unknown atom's name failed with %v", err)
	}
	var unchecked []*x11.Error
	done := make(chan struct{}, 1)
	conn.OnError(func(e *x11.Error) { unchecked = append(unchecked, e); done <- struct{}{} })
	conn.Send(201, 0, nil)
	<-done
	if len(unchecked) != 1 || unchecked[0].Major != 201 {
		t.Errorf("an unchecked request's errors are %v", unchecked)
	}
	// The connection works on after its errors.
	if err := conn.Sync(); err != nil {
		t.Error(err)
	}
	if _, err := conn.Need("NO-SUCH-EXTENSION"); err == nil {
		t.Error("a missing extension was found")
	}
}

// TestSequenceWraps sends more requests without replies than 16 bits of
// sequence number count, which replies after must still match.
func TestSequenceWraps(t *testing.T) {
	conn := connect(t, x11test.New(t))
	for range 70000 {
		if err := conn.Send(43, 0, nil); err != nil { // GetInputFocus, its reply unread
			t.Fatal(err)
		}
	}
	for range 3 {
		if _, err := conn.Atom("WRAP"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Geometry(x11test.Root); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRandR(t *testing.T) {
	s := x11test.New(t)
	s.Lock()
	s.Outputs = append(s.Outputs, &x11test.Output{ID: 0x41, Name: "HDMI-1", Modes: []uint32{0x51}, Crtc: 0x31, X: 1920, Mode: 0x51})
	s.Width = 1920 + 1280
	s.Unlock()
	conn := connect(t, s)
	res, heads, err := conn.Heads()
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 2 || heads[0].Output.Name != "DP-1" || heads[1].Crtc.Area != (x11.Area{X: 1920, Width: 1280, Height: 720}) {
		t.Fatalf("heads %+v", heads)
	}
	if m := res.Modes[0x50]; m.Width != 1920 || m.Height != 1080 || m.Refresh != 60 {
		t.Errorf("mode 0x50 is %+v", m)
	}
	if a, err := conn.PrimaryArea(); err != nil || a != (x11.Area{Width: 1920, Height: 1080}) {
		t.Errorf("the primary area is %+v, %v", a, err)
	}
	s.Lock()
	s.Primary = 0x41
	s.Unlock()
	if a, _ := conn.PrimaryArea(); a != (x11.Area{X: 1920, Width: 1280, Height: 720}) {
		t.Errorf("the primary output's area is %+v", a)
	}
	if err := conn.SetCrtc(0x30, res.ConfigTime+1, 0, 0, 0x51, 1, []uint32{0x40}); !errors.Is(err, x11.ErrConfigChanged) {
		t.Errorf("a stale configuration set with %v", err)
	}
	if conn.IsXwayland() {
		t.Error("the fake server is taken for Xwayland")
	}
}
