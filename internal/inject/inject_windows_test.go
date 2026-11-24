package inject

import (
	"testing"
	"unsafe"
)

// TestWinKeys checks that Windows takes every key of a full PC keyboard,
// each by a scan code of its own.
func TestWinKeys(t *testing.T) {
	has := func(u Usage) bool {
		_, scan := winKeys[u]
		_, vk := winVirtualKeys[u]
		if scan && vk {
			t.Errorf("usage %#x is both a scan code and a virtual key", u)
		}
		return scan || vk
	}
	for u := KeyA; u <= KeyF24; u++ {
		if !has(u) {
			t.Errorf("usage %#x has no Windows key", u)
		}
	}
	for u := KeyLeftCtrl; u <= KeyRightGUI; u++ {
		if !has(u) {
			t.Errorf("modifier %#x has no Windows key", u)
		}
	}
	seen := map[uint16]Usage{}
	for u, scan := range winKeys {
		if other, ok := seen[scan]; ok && u != KeyNonUSHash && other != KeyNonUSHash {
			t.Errorf("usages %#x and %#x are both scan code %#x", u, other, scan)
		}
		seen[scan] = u
	}
}

// TestAbsolute checks that every pixel's coordinate maps back to it as
// Windows maps them.
func TestAbsolute(t *testing.T) {
	for _, size := range []int{1, 768, 1080, 1440, 2160, 2560, 3840, 7680} {
		for v := range size {
			if got := int(absolute(v, size)) * size / 65536; got != v {
				t.Fatalf("pixel %d of %d maps to %d", v, size, got)
			}
		}
		if got := absolute(size+10, size); int(got)*size/65536 != size-1 {
			t.Errorf("a pixel past %d is not clamped to the last", size)
		}
		if got := absolute(-5, size); got != 0 {
			t.Errorf("a pixel before 0 maps to %d", got)
		}
	}
}

// TestInputLayout checks INPUT's layout against WinUser.h's on 64-bit
// Windows.
func TestInputLayout(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("the sizes are 64-bit Windows'")
	}
	var in input
	if s, o := unsafe.Sizeof(in), unsafe.Offsetof(in.mi); s != 40 || o != 8 {
		t.Errorf("INPUT is %d bytes with its union at %d, want 40 and 8", s, o)
	}
	var k keyInput
	if s, o := unsafe.Sizeof(k), unsafe.Offsetof(k.extra); s != 24 || o != 16 {
		t.Errorf("KEYBDINPUT is %d bytes with dwExtraInfo at %d, want 24 and 16", s, o)
	}
}
