package rfb

// X11 keysyms used by RFB KeyEvent (RFC 6143 §7.5.4).
const (
	xkBackSpace   uint32 = 0xFF08
	xkTab         uint32 = 0xFF09
	xkReturn      uint32 = 0xFF0D
	xkPause       uint32 = 0xFF13
	xkScrollLock  uint32 = 0xFF14
	xkEscape      uint32 = 0xFF1B
	xkHome        uint32 = 0xFF50
	xkLeft        uint32 = 0xFF51
	xkUp          uint32 = 0xFF52
	xkRight       uint32 = 0xFF53
	xkDown        uint32 = 0xFF54
	xkPageUp      uint32 = 0xFF55
	xkPageDown    uint32 = 0xFF56
	xkEnd         uint32 = 0xFF57
	xkPrint       uint32 = 0xFF61
	xkInsert      uint32 = 0xFF63
	xkMenu        uint32 = 0xFF67
	xkNumLock     uint32 = 0xFF7F
	xkKPEnter     uint32 = 0xFF8D
	xkKPMultiply  uint32 = 0xFFAA
	xkKPAdd       uint32 = 0xFFAB
	xkKPSubtract  uint32 = 0xFFAD
	xkKPDecimal   uint32 = 0xFFAE
	xkKPDivide    uint32 = 0xFFAF
	xkKP0         uint32 = 0xFFB0
	xkKPEqual     uint32 = 0xFFBD
	xkF1          uint32 = 0xFFBE
	xkShiftL      uint32 = 0xFFE1
	xkShiftR      uint32 = 0xFFE2
	xkControlL    uint32 = 0xFFE3
	xkControlR    uint32 = 0xFFE4
	xkCapsLock    uint32 = 0xFFE5
	xkAltL        uint32 = 0xFFE9
	xkAltR        uint32 = 0xFFEA
	xkSuperL      uint32 = 0xFFEB
	xkSuperR      uint32 = 0xFFEC
	xkDelete      uint32 = 0xFFFF
	xkUnicodeBase uint32 = 0x01000000
)

type keyPair struct{ normal, shifted uint32 }

var hidPrintableTable = [256]keyPair{
	0x1E: {'1', '!'},
	0x1F: {'2', '@'},
	0x20: {'3', '#'},
	0x21: {'4', '$'},
	0x22: {'5', '%'},
	0x23: {'6', '^'},
	0x24: {'7', '&'},
	0x25: {'8', '*'},
	0x26: {'9', '('},
	0x27: {'0', ')'},
	0x2C: {' ', ' '},
	0x2D: {'-', '_'},
	0x2E: {'=', '+'},
	0x2F: {'[', '{'},
	0x30: {']', '}'},
	0x31: {'\\', '|'},
	0x32: {'#', '~'},
	0x33: {';', ':'},
	0x34: {'\'', '"'},
	0x35: {'`', '~'},
	0x36: {',', '<'},
	0x37: {'.', '>'},
	0x38: {'/', '?'},
	0x64: {'\\', '|'},
}

var hidSpecialTable = [256]uint32{
	0x28: xkReturn,
	0x29: xkEscape,
	0x2A: xkBackSpace,
	0x2B: xkTab,
	0x39: xkCapsLock,
	0x46: xkPrint,
	0x47: xkScrollLock,
	0x48: xkPause,
	0x49: xkInsert,
	0x4A: xkHome,
	0x4B: xkPageUp,
	0x4C: xkDelete,
	0x4D: xkEnd,
	0x4E: xkPageDown,
	0x4F: xkRight,
	0x50: xkLeft,
	0x51: xkDown,
	0x52: xkUp,
	0x53: xkNumLock,
	0x54: xkKPDivide,
	0x55: xkKPMultiply,
	0x56: xkKPSubtract,
	0x57: xkKPAdd,
	0x58: xkKPEnter,
	0x62: xkKP0,
	0x63: xkKPDecimal,
	0x65: xkMenu,
	0x67: xkKPEqual,
	0xE0: xkControlL,
	0xE1: xkShiftL,
	0xE2: xkAltL,
	0xE3: xkSuperL,
	0xE4: xkControlR,
	0xE5: xkShiftR,
	0xE6: xkAltR,
	0xE7: xkSuperR,
}

// hidToKeysym converts a USB HID keyboard usage (page 0x07) to an X11 keysym,
// taking the current Shift state into account for printable keys.
func hidToKeysym(usage uint16, shifted bool) (uint32, bool) {
	switch {
	case usage >= 0x04 && usage <= 0x1D: // KeyA..KeyZ
		base := uint32('a')
		if shifted {
			base = uint32('A')
		}
		return base + uint32(usage-0x04), true
	case usage >= 0x3A && usage <= 0x45: // F1..F12
		return xkF1 + uint32(usage-0x3A), true
	case usage >= 0x68 && usage <= 0x73: // F13..F24
		return xkF1 + 12 + uint32(usage-0x68), true
	case usage >= 0x59 && usage <= 0x61: // Keypad 1..9
		return xkKP0 + 1 + uint32(usage-0x59), true
	}
	if usage < 256 {
		if p := hidPrintableTable[usage]; p.normal != 0 {
			if shifted {
				return p.shifted, true
			}
			return p.normal, true
		}
		if sym := hidSpecialTable[usage]; sym != 0 {
			return sym, true
		}
	}
	return 0, false
}

// runeToKeysym converts a Unicode rune to an X11 keysym for RFB KeyEvent.
func runeToKeysym(r rune) (uint32, bool) {
	switch r {
	case '\r', '\n':
		return xkReturn, true
	case '\t':
		return xkTab, true
	case '\b':
		return xkBackSpace, true
	}
	if (r >= 0x0020 && r <= 0x007E) || (r >= 0x00A0 && r <= 0x00FF) {
		return uint32(r), true
	}
	if r >= 0x0100 && r <= 0x10FFFF {
		return xkUnicodeBase | uint32(r), true
	}
	return 0, false
}
