package inject

// evdevKeys maps usages to Linux's evdev key codes, the KEY_ constants of
// input-event-codes.h, as the kernel's HID driver maps a USB keyboard.
var evdevKeys = map[Usage]uint32{
	KeyA: 30, KeyB: 48, KeyC: 46, KeyD: 32, KeyE: 18, KeyF: 33, KeyG: 34,
	KeyH: 35, KeyI: 23, KeyJ: 36, KeyK: 37, KeyL: 38, KeyM: 50, KeyN: 49,
	KeyO: 24, KeyP: 25, KeyQ: 16, KeyR: 19, KeyS: 31, KeyT: 20, KeyU: 22,
	KeyV: 47, KeyW: 17, KeyX: 45, KeyY: 21, KeyZ: 44,

	Key1: 2, Key2: 3, Key3: 4, Key4: 5, Key5: 6, Key6: 7, Key7: 8, Key8: 9,
	Key9: 10, Key0: 11,

	KeyEnter: 28, KeyEscape: 1, KeyBackspace: 14, KeyTab: 15, KeySpace: 57,
	KeyMinus: 12, KeyEqual: 13, KeyLeftBracket: 26, KeyRightBracket: 27,
	KeyBackslash: 43, KeyNonUSHash: 43, KeySemicolon: 39, KeyQuote: 40,
	KeyGrave: 41, KeyComma: 51, KeyPeriod: 52, KeySlash: 53, KeyCapsLock: 58,
	KeyNonUSBackslash: 86, KeyApplication: 127, KeyPower: 116,

	KeyF1: 59, KeyF2: 60, KeyF3: 61, KeyF4: 62, KeyF5: 63, KeyF6: 64,
	KeyF7: 65, KeyF8: 66, KeyF9: 67, KeyF10: 68, KeyF11: 87, KeyF12: 88,
	KeyF13: 183, KeyF14: 184, KeyF15: 185, KeyF16: 186, KeyF17: 187,
	KeyF18: 188, KeyF19: 189, KeyF20: 190, KeyF21: 191, KeyF22: 192,
	KeyF23: 193, KeyF24: 194,
	KeyPrintScreen: 99, KeyScrollLock: 70, KeyPause: 119,

	KeyInsert: 110, KeyHome: 102, KeyPageUp: 104, KeyDelete: 111, KeyEnd: 107,
	KeyPageDown: 109, KeyRight: 106, KeyLeft: 105, KeyDown: 108, KeyUp: 103,

	KeyNumLock: 69, KeypadSlash: 98, KeypadAsterisk: 55, KeypadMinus: 74,
	KeypadPlus: 78, KeypadEnter: 96, KeypadPeriod: 83, KeypadEqual: 117,
	Keypad1: 79, Keypad2: 80, Keypad3: 81, Keypad4: 75, Keypad5: 76,
	Keypad6: 77, Keypad7: 71, Keypad8: 72, Keypad9: 73, Keypad0: 82,
	KeypadComma: 121,

	KeyIntl1: 89, KeyIntl2: 93, KeyIntl3: 124, KeyLang1: 122, KeyLang2: 123,

	KeyLeftCtrl: 29, KeyLeftShift: 42, KeyLeftAlt: 56, KeyLeftGUI: 125,
	KeyRightCtrl: 97, KeyRightShift: 54, KeyRightAlt: 100, KeyRightGUI: 126,
}

// evdev's pointer buttons, in server.Buttons' order: BTN_LEFT, BTN_RIGHT,
// BTN_MIDDLE, BTN_SIDE and BTN_EXTRA.
var evdevButtons = [...]uint32{0x110, 0x111, 0x112, 0x113, 0x114}
