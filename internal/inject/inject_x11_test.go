//go:build linux && !android

package inject

import (
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/x11"
	"github.com/nsgo-dev/nsgo-remote/internal/x11/x11test"
	"github.com/nsgo-dev/nsgo-remote/server"
)

func x11Injector(t *testing.T, s *x11test.Server) *xInjector {
	t.Helper()
	conn, err := s.Connect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	in, err := setupX11(conn)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestX11Input(t *testing.T) {
	s := x11test.New(t)
	in := x11Injector(t, s)
	in.Key(KeyA, true)
	in.Key(KeyLeftShift, true)
	in.Pointer(100, 200, server.Buttons(1))
	in.Pointer(5000, -4, server.Buttons(1))
	in.PointerDelta(5, -3, server.Buttons(3))
	in.Wheel(0, 240)
	in.Wheel(0, -60)
	in.Wheel(0, -60)
	in.Wheel(130, 0)
	in.Wheel(-130, 0) // with the 10 left over, one notch
	in.ReleaseAll()
	in.conn.Sync()
	want := []x11test.Input{
		{Type: x11.KeyPress, Detail: 38}, {Type: x11.KeyPress, Detail: 50},
		{Type: x11.MotionNotify, X: 100, Y: 200}, {Type: x11.ButtonPress, Detail: 1},
		{Type: x11.MotionNotify, X: 1919, Y: 0},
		{Type: x11.MotionNotify, Detail: 1, X: 5, Y: -3}, {Type: x11.ButtonPress, Detail: 3},
		{Type: x11.ButtonPress, Detail: 4}, {Type: x11.ButtonRelease, Detail: 4},
		{Type: x11.ButtonPress, Detail: 4}, {Type: x11.ButtonRelease, Detail: 4},
		{Type: x11.ButtonPress, Detail: 5}, {Type: x11.ButtonRelease, Detail: 5},
		{Type: x11.ButtonPress, Detail: 7}, {Type: x11.ButtonRelease, Detail: 7},
		{Type: x11.ButtonPress, Detail: 6}, {Type: x11.ButtonRelease, Detail: 6},
		{Type: x11.ButtonRelease, Detail: 1}, {Type: x11.ButtonRelease, Detail: 3},
		{Type: x11.KeyRelease, Detail: 50}, {Type: x11.KeyRelease, Detail: 38},
	}
	if got := s.Input(); !slices.Equal(got, want) {
		t.Errorf("faked\n%v\nwant\n%v", got, want)
	}
}

// TestX11PrimaryArea moves the pointer within the primary output, which
// lies right of another.
func TestX11PrimaryArea(t *testing.T) {
	s := x11test.New(t)
	s.Lock()
	s.Outputs = append(s.Outputs, &x11test.Output{ID: 0x41, Name: "HDMI-1", Modes: []uint32{0x51}, Crtc: 0x31, X: 1920, Mode: 0x51})
	s.Primary = 0x41
	s.Width = 1920 + 1280
	s.Unlock()
	in := x11Injector(t, s)
	in.Pointer(10, 10, 0)
	in.Pointer(2000, 900, 0)
	in.conn.Sync()
	want := []x11test.Input{{Type: x11.MotionNotify, X: 1930, Y: 10}, {Type: x11.MotionNotify, X: 1920 + 1279, Y: 719}}
	if got := s.Input(); !slices.Equal(got, want) {
		t.Errorf("faked %v, want %v", got, want)
	}
}

func TestX11Text(t *testing.T) {
	settle, restore := mapSettle, mapRestore
	mapSettle, mapRestore = 0, 50*time.Millisecond
	t.Cleanup(func() { mapSettle, mapRestore = settle, restore })
	s := x11test.New(t)
	in := x11Injector(t, s)
	s.Lock()
	before := slices.Clone(s.Keymap)
	s.Unlock()

	text := "aé€\n\x01😀"
	// More distinct characters than spare key codes type in batches.
	for r := 'A'; r < 'A'+maxSpareKeys+8; r++ {
		text += string(r)
	}
	in.Text(text)
	var want []uint32
	for _, r := range text {
		if sym := runeKeysym(r); sym != 0 {
			want = append(want, sym)
		}
	}
	if got := s.Typed(); !slices.Equal(got, want) {
		t.Errorf("typed %#x, want %#x", got, want)
	}
	if want[1] != 0xE9 || want[2] != 0x10020AC || want[3] != 0xFF0D || want[4] != 0x101F600 {
		t.Errorf("keysyms %#x", want[:5])
	}
	time.Sleep(200 * time.Millisecond)
	s.Lock()
	after := slices.Clone(s.Keymap)
	s.Unlock()
	if !slices.Equal(after, before) {
		t.Error("text left the keymap changed")
	}
}
