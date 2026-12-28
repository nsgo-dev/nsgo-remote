package client

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/core"
)

// codeToHID maps W3C UI Events KeyboardEvent.code values to USB HID keyboard
// page (0x07) usages, matching the server's internal/inject table.
var codeToHID = map[string]uint16{
	"KeyA":           0x04,
	"KeyB":           0x05,
	"KeyC":           0x06,
	"KeyD":           0x07,
	"KeyE":           0x08,
	"KeyF":           0x09,
	"KeyG":           0x0a,
	"KeyH":           0x0b,
	"KeyI":           0x0c,
	"KeyJ":           0x0d,
	"KeyK":           0x0e,
	"KeyL":           0x0f,
	"KeyM":           0x10,
	"KeyN":           0x11,
	"KeyO":           0x12,
	"KeyP":           0x13,
	"KeyQ":           0x14,
	"KeyR":           0x15,
	"KeyS":           0x16,
	"KeyT":           0x17,
	"KeyU":           0x18,
	"KeyV":           0x19,
	"KeyW":           0x1a,
	"KeyX":           0x1b,
	"KeyY":           0x1c,
	"KeyZ":           0x1d,
	"Digit1":         0x1e,
	"Digit2":         0x1f,
	"Digit3":         0x20,
	"Digit4":         0x21,
	"Digit5":         0x22,
	"Digit6":         0x23,
	"Digit7":         0x24,
	"Digit8":         0x25,
	"Digit9":         0x26,
	"Digit0":         0x27,
	"Enter":          0x28,
	"Escape":         0x29,
	"Backspace":      0x2a,
	"Tab":            0x2b,
	"Space":          0x2c,
	"Minus":          0x2d,
	"Equal":          0x2e,
	"BracketLeft":    0x2f,
	"BracketRight":   0x30,
	"Backslash":      0x31,
	"Semicolon":      0x33,
	"Quote":          0x34,
	"Backquote":      0x35,
	"Comma":          0x36,
	"Period":         0x37,
	"Slash":          0x38,
	"CapsLock":       0x39,
	"F1":             0x3a,
	"F2":             0x3b,
	"F3":             0x3c,
	"F4":             0x3d,
	"F5":             0x3e,
	"F6":             0x3f,
	"F7":             0x40,
	"F8":             0x41,
	"F9":             0x42,
	"F10":            0x43,
	"F11":            0x44,
	"F12":            0x45,
	"PrintScreen":    0x46,
	"ScrollLock":     0x47,
	"Pause":          0x48,
	"Insert":         0x49,
	"Home":           0x4a,
	"PageUp":         0x4b,
	"Delete":         0x4c,
	"End":            0x4d,
	"PageDown":       0x4e,
	"ArrowRight":     0x4f,
	"ArrowLeft":      0x50,
	"ArrowDown":      0x51,
	"ArrowUp":        0x52,
	"NumLock":        0x53,
	"NumpadDivide":   0x54,
	"NumpadMultiply": 0x55,
	"NumpadSubtract": 0x56,
	"NumpadAdd":      0x57,
	"NumpadEnter":    0x58,
	"Numpad1":        0x59,
	"Numpad2":        0x5a,
	"Numpad3":        0x5b,
	"Numpad4":        0x5c,
	"Numpad5":        0x5d,
	"Numpad6":        0x5e,
	"Numpad7":        0x5f,
	"Numpad8":        0x60,
	"Numpad9":        0x61,
	"Numpad0":        0x62,
	"NumpadDecimal":  0x63,
	"IntlBackslash":  0x64,
	"ContextMenu":    0x65,
	"Power":          0x66,
	"NumpadEqual":    0x67,
	"F13":            0x68,
	"F14":            0x69,
	"F15":            0x6a,
	"F16":            0x6b,
	"F17":            0x6c,
	"F18":            0x6d,
	"F19":            0x6e,
	"F20":            0x6f,
	"F21":            0x70,
	"F22":            0x71,
	"F23":            0x72,
	"F24":            0x73,
	"NumpadComma":    0x85,
	"IntlRo":         0x87,
	"KanaMode":       0x88,
	"IntlYen":        0x89,
	"Lang1":          0x90,
	"Lang2":          0x91,
	"ControlLeft":    0xe0,
	"ShiftLeft":      0xe1,
	"AltLeft":        0xe2,
	"MetaLeft":       0xe3,
	"ControlRight":   0xe4,
	"ShiftRight":     0xe5,
	"AltRight":       0xe6,
	"MetaRight":      0xe7,
}

// keyToHID maps NSGo's logical KeyEvent.Key names to USB HID usages when a
// platform or test does not provide KeyEvent.Code.
var keyToHID = map[string]uint16{
	"a": 0x04, "b": 0x05, "c": 0x06, "d": 0x07, "e": 0x08, "f": 0x09,
	"g": 0x0a, "h": 0x0b, "i": 0x0c, "j": 0x0d, "k": 0x0e, "l": 0x0f,
	"m": 0x10, "n": 0x11, "o": 0x12, "p": 0x13, "q": 0x14, "r": 0x15,
	"s": 0x16, "t": 0x17, "u": 0x18, "v": 0x19, "w": 0x1a, "x": 0x1b,
	"y": 0x1c, "z": 0x1d,
	"1": 0x1e, "2": 0x1f, "3": 0x20, "4": 0x21, "5": 0x22,
	"6": 0x23, "7": 0x24, "8": 0x25, "9": 0x26, "0": 0x27,
	"enter": 0x28, "return": 0x28, "escape": 0x29, "backspace": 0x2a,
	"tab": 0x2b, "space": 0x2c, " ": 0x2c,
	"-": 0x2d, "=": 0x2e, "[": 0x2f, "]": 0x30, "\\": 0x31,
	";": 0x33, "'": 0x34, "`": 0x35, ",": 0x36, ".": 0x37, "/": 0x38,
	"capslock": 0x39,
	"f1":       0x3a, "f2": 0x3b, "f3": 0x3c, "f4": 0x3d, "f5": 0x3e, "f6": 0x3f,
	"f7": 0x40, "f8": 0x41, "f9": 0x42, "f10": 0x43, "f11": 0x44, "f12": 0x45,
	"printscreen": 0x46, "scrolllock": 0x47, "pause": 0x48,
	"insert": 0x49, "home": 0x4a, "pageup": 0x4b,
	"delete": 0x4c, "end": 0x4d, "pagedown": 0x4e,
	"right": 0x4f, "left": 0x50, "down": 0x51, "up": 0x52,
	"numlock": 0x53,
	"ctrl":    0xe0, "shift": 0xe1, "alt": 0xe2, "meta": 0xe3,
}

// KeyUsage returns the USB HID usage of the key NSGo's KeyEvent.Key names,
// such as "escape", "left", "ctrl" or "a", which Session.Key sends; 0 for
// a name it does not know.
func KeyUsage(key string) uint16 { return keyToHID[strings.ToLower(key)] }

// hidUsage returns the USB HID keyboard-page usage for a KeyEvent, preferring
// the physical Code and falling back to Key when Code is empty.
func hidUsage(e core.KeyEvent) uint16 {
	if e.Code != "" {
		return codeToHID[e.Code]
	}
	return keyToHID[strings.ToLower(e.Key)]
}

// typedText returns the text a KeyEvent typed when it has no physical HID
// usage (such as IME or non-ASCII text) and no shortcut modifiers are held.
func typedText(e core.KeyEvent) string {
	if e.Key == "" || e.Modifiers.Control || e.Modifiers.Alt || e.Modifiers.Platform {
		return ""
	}
	if utf8.RuneCountInString(e.Key) == 1 {
		r, _ := utf8.DecodeRuneInString(e.Key)
		if unicode.IsPrint(r) {
			return e.Key
		}
		return ""
	}
	// Multi-rune text from an input method has non-ASCII runes or spaces;
	// ASCII-only multi-letter words are named keys such as "escape" or "f1".
	for _, r := range e.Key {
		if r > unicode.MaxASCII && unicode.IsPrint(r) {
			return e.Key
		}
	}
	return ""
}

// usKeyName returns the US keyboard's name of the key e pressed where the
// layout types a letter of another script there, such as Cyrillic, as OnKey
// matches it too; "" for any other key.
func usKeyName(e core.KeyEvent) string {
	r, _ := utf8.DecodeRuneInString(e.Key)
	if r < utf8.RuneSelf || r == utf8.RuneError || unicode.In(r, unicode.Latin, unicode.Common, unicode.Inherited) {
		return ""
	}
	if usage := codeToHID[e.Code]; usage != 0 {
		for name, u := range keyToHID {
			if u == usage && len(name) == 1 {
				return name
			}
		}
	}
	return ""
}
