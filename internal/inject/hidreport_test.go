package inject

import (
	"bytes"
	"slices"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// TestHIDKeyboard checks the keyboard report: modifiers in a byte, then a
// bit for each usage the injector sends, any number held at once.
func TestHIDKeyboard(t *testing.T) {
	var k hidKeyboard
	for u := KeyA; u <= KeyF24; u++ {
		if !k.set(u, true) {
			t.Errorf("usage %#x has no bit", u)
		}
	}
	for _, u := range []Usage{KeypadComma, KeyIntl1, KeyIntl2, KeyIntl3, KeyLang1, KeyLang2, KeyLeftCtrl, KeyRightGUI} {
		if !k.set(u, true) {
			t.Errorf("usage %#x has no bit", u)
		}
	}
	if k.set(0xA4, true) || k.set(0x03, true) {
		t.Error("usages beyond the bitmap were taken")
	}
	k = hidKeyboard{}
	k.set(KeyLeftShift, true)
	k.set(KeyA, true)
	k.set(KeyZ, true)
	k.set(KeyLang2, true)
	r := k.report(nil)
	if len(r) != keyboardReportSize || r[0] != reportKeyboard || r[1] != 0x02 {
		t.Fatalf("report % x", r)
	}
	bit := func(u Usage) bool { i := u - keyBitmapFirst; return r[2+i/8]&(1<<(i%8)) != 0 }
	for _, u := range []Usage{KeyA, KeyZ, KeyLang2} {
		if !bit(u) {
			t.Errorf("usage %#x is not set in % x", u, r)
		}
	}
	k.set(KeyA, false)
	if r := k.report(nil); r[2]&1 != 0 {
		t.Errorf("A stayed down: % x", r)
	}
}

// TestPointerReport checks a mouse report's layout: report ID, buttons in
// HID's order, 16-bit X and Y, then wheel and pan.
func TestPointerReport(t *testing.T) {
	got := pointerReport(nil, reportRelative, server.ButtonLeft|server.ButtonForward, -2, 300, -1, 5)
	want := []byte{reportRelative, 0x11, 0xfe, 0xff, 0x2c, 0x01, 0xff, 0x05}
	if !bytes.Equal(got, want) || len(got) != pointerReportSize {
		t.Errorf("report % x, want % x", got, want)
	}
}

// TestHIDAbsolute checks that each pixel's coordinate lands on it however
// Windows rounds the way to its 0–65535.
func TestHIDAbsolute(t *testing.T) {
	for _, size := range []int{1, 768, 800, 1080, 1280, 1440, 2160, 3840, 7680} {
		for v := range size {
			a := hidAbsolute(v, size)
			if a < 0 || a > absoluteMax {
				t.Fatalf("pixel %d of %d maps to %d", v, size, a)
			}
			for _, norm := range []int{a * 65535 / absoluteMax, (a*65535 + absoluteMax - 1) / absoluteMax, a * 2} {
				if got := norm * size / 65536; got != v {
					t.Fatalf("pixel %d of %d maps to %d, back to %d", v, size, a, got)
				}
			}
		}
		if hidAbsolute(size+5, size) != hidAbsolute(size-1, size) || hidAbsolute(-5, size) != hidAbsolute(0, size) {
			t.Errorf("pixels off a %d side are not clamped", size)
		}
	}
}

// TestRelativeReports checks that a long move goes in steps whose sum is
// the move, with buttons changing only after it.
func TestRelativeReports(t *testing.T) {
	b := relativeReports(nil, 70000, -5, server.ButtonRight, 0)
	var sx, sy int
	n := len(b) / pointerReportSize
	for i := range n {
		r := b[i*pointerReportSize:]
		sx += int(int16(uint16(r[2]) | uint16(r[3])<<8))
		sy += int(int16(uint16(r[4]) | uint16(r[5])<<8))
		want := byte(server.ButtonRight)
		if i == n-1 {
			want = 0
		}
		if r[1] != want {
			t.Errorf("step %d holds buttons %#x, want %#x", i, r[1], want)
		}
	}
	if sx != 70000 || sy != -5 {
		t.Errorf("steps add to %d, %d", sx, sy)
	}
	if last := b[len(b)-pointerReportSize:]; last[2] != 0 || last[3] != 0 {
		t.Errorf("the release moved: % x", last)
	}
	if b := relativeReports(nil, 0, 0, 0, server.ButtonLeft); len(b) != pointerReportSize || b[1] != 1 {
		t.Errorf("a press in place is % x", b)
	}
}

// TestWheel checks that parts of a notch add up and many notches go in
// reports a byte carries.
func TestWheel(t *testing.T) {
	var acc int
	for _, step := range []struct{ delta, want int }{{40, 0}, {40, 0}, {40, 1}, {-200, -1}, {-40, -1}, {360, 3}} {
		if got := wheelNotches(&acc, step.delta); got != step.want {
			t.Errorf("after %d, %d notches, want %d", step.delta, got, step.want)
		}
	}
	b := wheelReports(nil, 0, -300, server.ButtonMiddle)
	var sum int
	for i := 0; i < len(b); i += pointerReportSize {
		sum += int(int8(b[i+6]))
		if b[i+1] != byte(server.ButtonMiddle) {
			t.Errorf("a wheel report changed the buttons: % x", b[i:i+pointerReportSize])
		}
	}
	if sum != -300 || len(b) != 3*pointerReportSize {
		t.Errorf("%d reports scroll %d", len(b)/pointerReportSize, sum)
	}
}

// TestReportRuns checks reports split where their collection changes.
func TestReportRuns(t *testing.T) {
	var k hidKeyboard
	b := k.report(nil)
	b = k.report(b)
	b = pointerReport(b, reportAbsolute, 0, 1, 2, 0, 0)
	b = pointerReport(b, reportRelative, 1, 0, 0, 0, 0)
	b = pointerReport(b, reportRelative, 0, 0, 0, 0, 0)
	runs := reportRuns(b)
	var sizes []int
	for _, r := range runs {
		sizes = append(sizes, len(r))
	}
	if !slices.Equal(sizes, []int{2 * keyboardReportSize, pointerReportSize, 2 * pointerReportSize}) {
		t.Errorf("runs of %v bytes", sizes)
	}
}

// TestTextSegments checks that line breaks and tabs become keys between
// runs of text to paste.
func TestTextSegments(t *testing.T) {
	got := textSegments("a b\r\n世界\n\t🙂\r")
	want := []textSegment{{text: "a b"}, {key: KeyEnter}, {text: "世界"}, {key: KeyEnter}, {key: KeyTab}, {text: "🙂"}, {key: KeyEnter}}
	if !slices.Equal(got, want) {
		t.Errorf("segments %+v, want %+v", got, want)
	}
	if got := textSegments(""); len(got) != 0 {
		t.Errorf("no text gives %+v", got)
	}
}
