package inject

// extended marks a scan code sent after the E0 prefix, as the keys a PC
// keyboard added beside the original ones.
const extended = 0xE000

// winKeys maps usages to Set 1 scan codes, which Windows turns into keys
// through the user's layout as it does a keyboard's. Keys without a scan
// of their own are in winVirtualKeys.
var winKeys = map[Usage]uint16{
	KeyA: 0x1E, KeyB: 0x30, KeyC: 0x2E, KeyD: 0x20, KeyE: 0x12, KeyF: 0x21,
	KeyG: 0x22, KeyH: 0x23, KeyI: 0x17, KeyJ: 0x24, KeyK: 0x25, KeyL: 0x26,
	KeyM: 0x32, KeyN: 0x31, KeyO: 0x18, KeyP: 0x19, KeyQ: 0x10, KeyR: 0x13,
	KeyS: 0x1F, KeyT: 0x14, KeyU: 0x16, KeyV: 0x2F, KeyW: 0x11, KeyX: 0x2D,
	KeyY: 0x15, KeyZ: 0x2C,

	Key1: 0x02, Key2: 0x03, Key3: 0x04, Key4: 0x05, Key5: 0x06,
	Key6: 0x07, Key7: 0x08, Key8: 0x09, Key9: 0x0A, Key0: 0x0B,

	KeyEnter: 0x1C, KeyEscape: 0x01, KeyBackspace: 0x0E, KeyTab: 0x0F, KeySpace: 0x39,
	KeyMinus: 0x0C, KeyEqual: 0x0D, KeyLeftBracket: 0x1A, KeyRightBracket: 0x1B,
	KeyBackslash: 0x2B, KeyNonUSHash: 0x2B, KeySemicolon: 0x27, KeyQuote: 0x28,
	KeyGrave: 0x29, KeyComma: 0x33, KeyPeriod: 0x34, KeySlash: 0x35,
	KeyCapsLock: 0x3A, KeyNonUSBackslash: 0x56, KeyApplication: extended | 0x5D,
	KeyPower: extended | 0x5E,

	KeyF1: 0x3B, KeyF2: 0x3C, KeyF3: 0x3D, KeyF4: 0x3E, KeyF5: 0x3F, KeyF6: 0x40,
	KeyF7: 0x41, KeyF8: 0x42, KeyF9: 0x43, KeyF10: 0x44, KeyF11: 0x57, KeyF12: 0x58,
	KeyF13: 0x64, KeyF14: 0x65, KeyF15: 0x66, KeyF16: 0x67, KeyF17: 0x68, KeyF18: 0x69,
	KeyF19: 0x6A, KeyF20: 0x6B, KeyF21: 0x6C, KeyF22: 0x6D, KeyF23: 0x6E, KeyF24: 0x76,
	KeyPrintScreen: extended | 0x37, KeyScrollLock: 0x46,

	KeyInsert: extended | 0x52, KeyHome: extended | 0x47, KeyPageUp: extended | 0x49,
	KeyDelete: extended | 0x53, KeyEnd: extended | 0x4F, KeyPageDown: extended | 0x51,
	KeyRight: extended | 0x4D, KeyLeft: extended | 0x4B, KeyDown: extended | 0x50, KeyUp: extended | 0x48,

	KeypadSlash: extended | 0x35, KeypadAsterisk: 0x37, KeypadMinus: 0x4A,
	KeypadPlus: 0x4E, KeypadEnter: extended | 0x1C, KeypadPeriod: 0x53, KeypadEqual: 0x59,
	Keypad1: 0x4F, Keypad2: 0x50, Keypad3: 0x51, Keypad4: 0x4B, Keypad5: 0x4C,
	Keypad6: 0x4D, Keypad7: 0x47, Keypad8: 0x48, Keypad9: 0x49, Keypad0: 0x52,
	KeypadComma: 0x7E,

	KeyIntl1: 0x73, KeyIntl2: 0x70, KeyIntl3: 0x7D, KeyLang1: 0xF2, KeyLang2: 0xF1,

	KeyLeftCtrl: 0x1D, KeyLeftShift: 0x2A, KeyLeftAlt: 0x38, KeyLeftGUI: extended | 0x5B,
	KeyRightCtrl: extended | 0x1D, KeyRightShift: 0x36, KeyRightAlt: extended | 0x38, KeyRightGUI: extended | 0x5C,
}

// winVirtualKeys are the keys whose scan codes Windows reads only from a
// keyboard: Pause sends E1 1D 45, which no single scan code carries, and
// Num Lock shares 45 with it. They go as virtual keys.
var winVirtualKeys = map[Usage]uint16{
	KeyPause:   0x13, // VK_PAUSE
	KeyNumLock: 0x90, // VK_NUMLOCK
}
