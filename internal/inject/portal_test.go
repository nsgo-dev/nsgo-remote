package inject

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// fakeDesktop records a portal's notifications.
type fakeDesktop struct{ calls []string }

func (f *fakeDesktop) add(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}
func (f *fakeDesktop) PointerMotionAbsolute(x, y float64) { f.add("abs %g %g", x, y) }
func (f *fakeDesktop) PointerMotion(dx, dy float64)       { f.add("rel %g %g", dx, dy) }
func (f *fakeDesktop) PointerButton(b int32, p bool)      { f.add("button %#x %v", b, p) }
func (f *fakeDesktop) PointerAxisDiscrete(a uint32, s int32) {
	f.add("axis %d %d", a, s)
}
func (f *fakeDesktop) KeyboardKeycode(c int32, p bool) { f.add("key %d %v", c, p) }
func (f *fakeDesktop) KeyboardKeysym(s int32, p bool)  { f.add("sym %#x %v", s, p) }

func TestPortalInjector(t *testing.T) {
	fd := &fakeDesktop{}
	in := NewPortal(fd)
	in.Key(KeyLeftShift, true)
	in.Key(KeyA, true)
	in.Key(KeyA, false)
	in.Key(KeyLeftCtrl, true)
	in.Pointer(10, -5, server.ButtonLeft)
	in.Pointer(12, 6, server.ButtonLeft|server.ButtonRight)
	in.(server.PointerDeltaInjector).PointerDelta(3, -2, server.ButtonRight)
	in.Wheel(0, 60)
	in.Wheel(0, 60)
	in.Wheel(-240, -120)
	in.Text("a\né中\x01")
	in.(server.ReleaseInjector).ReleaseAll()
	in.(server.ReleaseInjector).ReleaseAll()
	want := []string{
		"key 42 true", "key 30 true", "key 30 false", "key 29 true",
		"abs 10 0", "button 0x110 true",
		"abs 12 6", "button 0x111 true",
		"rel 3 -2", "button 0x110 false",
		"axis 0 -1", "axis 0 1", "axis 1 -2",
		"sym 0x61 true", "sym 0x61 false", "sym 0xff0d true", "sym 0xff0d false",
		"sym 0xe9 true", "sym 0xe9 false", "sym 0x1004e2d true", "sym 0x1004e2d false",
		// ReleaseAll lets go of the button, then the keys newest first.
		"button 0x111 false", "key 29 false", "key 42 false",
	}
	if !reflect.DeepEqual(fd.calls, want) {
		t.Errorf("notifications\n got %q\nwant %q", fd.calls, want)
	}
}
