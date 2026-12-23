package inject

import (
	"time"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// The input reports of NSGo Remote's Windows HID driver
// (drivers/winhid/driver/public.h), one per top-level collection, each
// starting with its report ID.
const (
	reportKeyboard = 1
	reportAbsolute = 2
	reportRelative = 3

	keyboardReportSize = 22
	pointerReportSize  = 8

	// keyBitmapFirst is the usage of the keyboard bitmap's first bit,
	// which covers keyBitmapSize·8 usages.
	keyBitmapFirst = KeyA
	keyBitmapSize  = 20

	// absoluteMax is the largest absolute coordinate, at the screen's far
	// edge.
	absoluteMax = 32767
	// relativeMax is the most a relative report moves along an axis.
	relativeMax = 32767
	// wheelMax is the most notches a report scrolls.
	wheelMax = 127
)

// collectionGap is how long a report waits after one of another collection.
// Windows reads each collection as a device of its own, in no order
// between devices, so without it a key could reach an app before the click
// sent ahead of it that focused the app's field.
const collectionGap = 10 * time.Millisecond

// reportRuns splits reports, back to back, into runs of one collection's.
func reportRuns(reports []byte) [][]byte {
	var runs [][]byte
	start := 0
	for at := 0; at < len(reports); {
		size := pointerReportSize
		if reports[at] == reportKeyboard {
			size = keyboardReportSize
		}
		if at > start && reports[at] != reports[start] {
			runs = append(runs, reports[start:at])
			start = at
		}
		at += size
	}
	if start < len(reports) {
		runs = append(runs, reports[start:])
	}
	return runs
}

// hidKeyboard is the keyboard collection's state: every key it holds, as
// a keyboard's report carries them all.
type hidKeyboard struct {
	mods Modifiers
	keys [keyBitmapSize]byte
}

// set presses or releases usage and reports whether the keyboard has it.
func (k *hidKeyboard) set(usage Usage, down bool) bool {
	if k.mods.Update(usage, down) {
		return true
	}
	if usage < keyBitmapFirst || usage >= keyBitmapFirst+keyBitmapSize*8 {
		return false
	}
	i := usage - keyBitmapFirst
	if down {
		k.keys[i/8] |= 1 << (i % 8)
	} else {
		k.keys[i/8] &^= 1 << (i % 8)
	}
	return true
}

// report appends the keyboard's report to b.
func (k *hidKeyboard) report(b []byte) []byte {
	b = append(b, reportKeyboard, byte(k.mods))
	return append(b, k.keys[:]...)
}

// pointerReport appends a report of either mouse collection: the buttons
// held, which server.Buttons orders as HID's buttons 1 to 5, the position
// or motion, and the notches scrolled up and right.
func pointerReport(b []byte, id byte, buttons server.Buttons, x, y int, wheel, pan int) []byte {
	return append(b, id, byte(buttons&0x1f),
		byte(x), byte(x>>8), byte(y), byte(y>>8),
		byte(int8(wheel)), byte(int8(pan)))
}

// hidAbsolute returns the absolute coordinate of the middle of pixel v of a
// side size pixels long, clamping v to the side, so rounding on the way to
// Windows' 0–65535 still lands on the pixel.
func hidAbsolute(v, size int) int {
	if size <= 0 {
		return 0
	}
	v = max(0, min(v, size-1))
	return ((2*v+1)*absoluteMax + size) / (2 * size)
}

// relativeReports appends the reports moving by dx, dy in steps a report
// carries, holding prev, and the buttons pressed in the last, so they
// change after the move as Pointer's do.
func relativeReports(b []byte, dx, dy int, prev, pressed server.Buttons) []byte {
	for {
		sx := max(-relativeMax, min(dx, relativeMax))
		sy := max(-relativeMax, min(dy, relativeMax))
		dx, dy = dx-sx, dy-sy
		if dx == 0 && dy == 0 {
			if prev != pressed && (sx != 0 || sy != 0) {
				b = pointerReport(b, reportRelative, prev, sx, sy, 0, 0)
				sx, sy = 0, 0
			}
			return pointerReport(b, reportRelative, pressed, sx, sy, 0, 0)
		}
		b = pointerReport(b, reportRelative, prev, sx, sy, 0, 0)
	}
}

// wheelNotches takes 120ths of a notch into acc and returns the whole
// notches to scroll, keeping the rest for the next turn, since a HID
// wheel reports only whole ones.
func wheelNotches(acc *int, delta int) int {
	*acc += delta
	n := *acc / 120
	*acc -= n * 120
	return n
}

// wheelReports appends the relative reports scrolling by dy notches up
// and dx right, holding buttons.
func wheelReports(b []byte, dx, dy int, buttons server.Buttons) []byte {
	for dx != 0 || dy != 0 {
		sx := max(-wheelMax, min(dx, wheelMax))
		sy := max(-wheelMax, min(dy, wheelMax))
		dx, dy = dx-sx, dy-sy
		b = pointerReport(b, reportRelative, buttons, 0, 0, sy, sx)
	}
	return b
}

// textSegment is a run of text to paste, or a key standing for a control
// character.
type textSegment struct {
	text string
	key  Usage
}

// textSegments splits text at line breaks and tabs, a CR LF being one
// break.
func textSegments(text string) []textSegment {
	var segs []textSegment
	start := 0
	flush := func(end int) {
		if end > start {
			segs = append(segs, textSegment{text: text[start:end]})
		}
	}
	for i := 0; i < len(text); i++ {
		var key Usage
		switch text[i] {
		case '\r':
			key = KeyEnter
		case '\n':
			if i > 0 && text[i-1] == '\r' {
				flush(i)
				start = i + 1
				continue
			}
			key = KeyEnter
		case '\t':
			key = KeyTab
		default:
			continue
		}
		flush(i)
		segs = append(segs, textSegment{key: key})
		start = i + 1
	}
	flush(len(text))
	return segs
}
