package inject

import (
	"slices"
	"testing"
)

// TestUsages checks the constants against HID Usage Tables' keyboard page.
func TestUsages(t *testing.T) {
	for name, c := range map[string][2]Usage{
		"A":            {KeyA, 0x04},
		"Z":            {KeyZ, 0x1D},
		"1":            {Key1, 0x1E},
		"0":            {Key0, 0x27},
		"Enter":        {KeyEnter, 0x28},
		"Non-US #":     {KeyNonUSHash, 0x32},
		"Caps Lock":    {KeyCapsLock, 0x39},
		"F1":           {KeyF1, 0x3A},
		"F12":          {KeyF12, 0x45},
		"Print Screen": {KeyPrintScreen, 0x46},
		"Delete":       {KeyDelete, 0x4C},
		"Up":           {KeyUp, 0x52},
		"Num Lock":     {KeyNumLock, 0x53},
		"Keypad 1":     {Keypad1, 0x59},
		"Keypad 0":     {Keypad0, 0x62},
		"Non-US \\":    {KeyNonUSBackslash, 0x64},
		"Keypad =":     {KeypadEqual, 0x67},
		"F13":          {KeyF13, 0x68},
		"F24":          {KeyF24, 0x73},
	} {
		if c[0] != c[1] {
			t.Errorf("%s is %#x, want %#x", name, c[0], c[1])
		}
	}
}

func TestModifiers(t *testing.T) {
	var m Modifiers
	if m.Update(KeyA, true) {
		t.Error("A is a modifier")
	}
	m.Update(KeyLeftShift, true)
	m.Update(KeyRightGUI, true)
	if m != 1<<1|1<<7 {
		t.Errorf("modifiers %08b, want the boot report's bits 1 and 7", m)
	}
	if !m.Shift() || !m.GUI() || m.Ctrl() || m.Alt() {
		t.Errorf("modifiers %08b: shift %v, GUI %v, ctrl %v, alt %v", m, m.Shift(), m.GUI(), m.Ctrl(), m.Alt())
	}
	m.Update(KeyLeftShift, false)
	if m.Shift() || !m.Has(KeyRightGUI) {
		t.Errorf("after releasing shift, modifiers %08b", m)
	}
}

func TestHeld(t *testing.T) {
	var h held
	h.update(KeyLeftCtrl, true)
	h.update(KeyLeftShift, true)
	h.update(KeyA, true)
	h.update(KeyA, true) // a repeat holds it once
	h.update(KeyLeftShift, false)
	h.update(KeyB, false) // never pressed
	h.update(KeyRightAlt, true)
	if got, want := h.release(), []Usage{KeyRightAlt, KeyA, KeyLeftCtrl}; !slices.Equal(got, want) {
		t.Errorf("released %#x, want %#x newest first", got, want)
	}
	if got := h.release(); len(got) != 0 {
		t.Errorf("released %#x again, want none", got)
	}
}
