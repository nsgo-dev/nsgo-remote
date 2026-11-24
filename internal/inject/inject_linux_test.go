package inject

import (
	"strings"
	"testing"
)

// TestEvdevKeys checks that Linux takes every key of the keyboard page the
// usages name, each on a key code of its own but Non-US #, which the kernel
// also gives Backslash.
func TestEvdevKeys(t *testing.T) {
	usages := []Usage{KeypadComma, KeyIntl1, KeyIntl2, KeyIntl3, KeyLang1, KeyLang2}
	for u := KeyA; u <= KeyF24; u++ {
		usages = append(usages, u)
	}
	for u := KeyLeftCtrl; u <= KeyRightGUI; u++ {
		usages = append(usages, u)
	}
	for _, u := range usages {
		if _, ok := evdevKeys[u]; !ok {
			t.Errorf("usage %#x has no evdev key", u)
		}
	}
	seen := map[uint32]Usage{}
	for u, code := range evdevKeys {
		if other, ok := seen[code]; ok && u != KeyNonUSHash && other != KeyNonUSHash {
			t.Errorf("usages %#x and %#x are both evdev key %d", u, other, code)
		}
		seen[code] = u
	}
}

func TestTextKeymap(t *testing.T) {
	keymap, codes, n := textKeymap([]rune("a世\n\x01a🙂"))
	if n != 6 {
		t.Errorf("the keymap types %d runes, want all 6", n)
	}
	want := map[rune]uint32{'a': 1, '世': 2, '\n': 3, '🙂': 4}
	if len(codes) != len(want) {
		t.Errorf("codes %v, want %v", codes, want)
	}
	for r, code := range want {
		if codes[r] != code {
			t.Errorf("%q types key %d, want %d", r, codes[r], code)
		}
	}
	for _, line := range []string{"<T1> = 9;", "<T4> = 12;", "key <T1> { [ U0061 ] };", "key <T2> { [ U4E16 ] };", "key <T3> { [ Return ] };", "key <T4> { [ U1F642 ] };"} {
		if !strings.Contains(string(keymap), line) {
			t.Errorf("the keymap lacks %q:\n%s", line, keymap)
		}
	}

	var many []rune
	for i := range maxTextKeys + 10 {
		many = append(many, rune(0x4E00+i))
	}
	many = append(many, 0x4E00)
	if _, codes, n := textKeymap(many); n != maxTextKeys || len(codes) != maxTextKeys {
		t.Errorf("%d distinct runes fill a keymap with %d and type %d, want %d", len(many)-1, len(codes), n, maxTextKeys)
	}
}

// TestXKBState checks the modifiers the injector sends on the US layout.
func TestXKBState(t *testing.T) {
	if err := loadXKB(); err != nil {
		t.Skip(err)
	}
	s, err := newXKBState([]byte(fallbackKeymap))
	if err != nil {
		t.Skip(err) // no xkeyboard-config to include from
	}
	const shift, lock, ctrl, alt, super = 1, 2, 4, 8, 64
	press := func(u Usage, down bool) { s.key(evdevKeys[u], down) }
	press(KeyLeftShift, true)
	press(KeyRightCtrl, true)
	if d, _, _, _ := s.mods(); d != shift|ctrl {
		t.Errorf("Shift and Ctrl held give %#x", d)
	}
	press(KeyLeftShift, false)
	press(KeyRightCtrl, false)
	press(KeyLeftAlt, true)
	press(KeyLeftGUI, true)
	if d, _, _, _ := s.mods(); d != alt|super {
		t.Errorf("Alt and Super held give %#x", d)
	}
	press(KeyLeftAlt, false)
	press(KeyLeftGUI, false)
	press(KeyCapsLock, true)
	press(KeyCapsLock, false)
	if d, _, l, _ := s.mods(); d != 0 || l != lock {
		t.Errorf("Caps Lock pressed gives %#x locked %#x", d, l)
	}
}
