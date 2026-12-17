package inject

import "slices"

// Usage is a key's USB HID usage on the keyboard page (0x07), the physical
// key the protocol sends whatever the layout. Each backend maps these to its
// system's key codes.
type Usage = uint16

// The keyboard page's usages the backends map, named as in HID Usage Tables.
const (
	KeyA Usage = 0x04 + iota
	KeyB
	KeyC
	KeyD
	KeyE
	KeyF
	KeyG
	KeyH
	KeyI
	KeyJ
	KeyK
	KeyL
	KeyM
	KeyN
	KeyO
	KeyP
	KeyQ
	KeyR
	KeyS
	KeyT
	KeyU
	KeyV
	KeyW
	KeyX
	KeyY
	KeyZ
	Key1
	Key2
	Key3
	Key4
	Key5
	Key6
	Key7
	Key8
	Key9
	Key0
	KeyEnter
	KeyEscape
	KeyBackspace
	KeyTab
	KeySpace
	KeyMinus
	KeyEqual
	KeyLeftBracket
	KeyRightBracket
	KeyBackslash
	KeyNonUSHash
	KeySemicolon
	KeyQuote
	KeyGrave
	KeyComma
	KeyPeriod
	KeySlash
	KeyCapsLock
	KeyF1
	KeyF2
	KeyF3
	KeyF4
	KeyF5
	KeyF6
	KeyF7
	KeyF8
	KeyF9
	KeyF10
	KeyF11
	KeyF12
	KeyPrintScreen
	KeyScrollLock
	KeyPause
	KeyInsert
	KeyHome
	KeyPageUp
	KeyDelete
	KeyEnd
	KeyPageDown
	KeyRight
	KeyLeft
	KeyDown
	KeyUp
	KeyNumLock
	KeypadSlash
	KeypadAsterisk
	KeypadMinus
	KeypadPlus
	KeypadEnter
	Keypad1
	Keypad2
	Keypad3
	Keypad4
	Keypad5
	Keypad6
	Keypad7
	Keypad8
	Keypad9
	Keypad0
	KeypadPeriod
	KeyNonUSBackslash
	KeyApplication
	KeyPower
	KeypadEqual
	KeyF13
	KeyF14
	KeyF15
	KeyF16
	KeyF17
	KeyF18
	KeyF19
	KeyF20
	KeyF21
	KeyF22
	KeyF23
	KeyF24
)

const (
	KeypadComma   Usage = 0x85
	KeyIntl1      Usage = 0x87 // ろ on Japanese keyboards
	KeyIntl2      Usage = 0x88 // かな
	KeyIntl3      Usage = 0x89 // ¥
	KeyLang1      Usage = 0x90 // 한/영, or かな on a Mac
	KeyLang2      Usage = 0x91 // 漢字, or 英数 on a Mac
	KeyLeftCtrl   Usage = 0xE0
	KeyLeftShift  Usage = 0xE1
	KeyLeftAlt    Usage = 0xE2
	KeyLeftGUI    Usage = 0xE3
	KeyRightCtrl  Usage = 0xE4
	KeyRightShift Usage = 0xE5
	KeyRightAlt   Usage = 0xE6
	KeyRightGUI   Usage = 0xE7
)

// Modifiers are the modifier keys held, bit i for usage 0xE0 + i as in a
// HID boot keyboard's report. Backends whose events carry the modifiers'
// state keep it here, so it follows the client's keys and not the server's.
type Modifiers uint8

// Update records usage pressed or released, and reports whether it is a
// modifier.
func (m *Modifiers) Update(usage Usage, down bool) bool {
	if usage < KeyLeftCtrl || usage > KeyRightGUI {
		return false
	}
	bit := Modifiers(1) << (usage - KeyLeftCtrl)
	if down {
		*m |= bit
	} else {
		*m &^= bit
	}
	return true
}

// Has reports whether usage, a modifier, is held.
func (m Modifiers) Has(usage Usage) bool {
	return usage >= KeyLeftCtrl && usage <= KeyRightGUI && m&(1<<(usage-KeyLeftCtrl)) != 0
}

// Ctrl, Shift, Alt and GUI report whether either key of a kind is held.
func (m Modifiers) Ctrl() bool  { return m.Has(KeyLeftCtrl) || m.Has(KeyRightCtrl) }
func (m Modifiers) Shift() bool { return m.Has(KeyLeftShift) || m.Has(KeyRightShift) }
func (m Modifiers) Alt() bool   { return m.Has(KeyLeftAlt) || m.Has(KeyRightAlt) }
func (m Modifiers) GUI() bool   { return m.Has(KeyLeftGUI) || m.Has(KeyRightGUI) }

// held are the keys an injector pressed and has not released, in the order
// they were pressed, so a session that ends with keys down can release them.
type held []Usage

// update records usage pressed or released.
func (h *held) update(usage Usage, down bool) {
	i := slices.Index(*h, usage)
	switch {
	case down && i < 0:
		*h = append(*h, usage)
	case !down && i >= 0:
		*h = slices.Delete(*h, i, i+1)
	}
}

// release forgets the held keys and returns them newest first, the order a
// chord lets go of them in.
func (h *held) release() []Usage {
	keys := *h
	*h = nil
	slices.Reverse(keys)
	return keys
}
