package inject

import (
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/clipboard"
	"github.com/nsgo-dev/nsgo-remote/internal/windows"
	"github.com/nsgo-dev/nsgo-remote/server"
)

var (
	vkKeyScanEx              = windows.User32.NewProc("VkKeyScanExW")
	mapVirtualKeyEx          = windows.User32.NewProc("MapVirtualKeyExW")
	getKeyboardLayout        = windows.User32.NewProc("GetKeyboardLayout")
	getForegroundWindow      = windows.User32.NewProc("GetForegroundWindow")
	getWindowThreadProcessId = windows.User32.NewProc("GetWindowThreadProcessId")
)

// hidInjector injects through NSGo Remote's HID driver, a keyboard and two
// mice to Windows, so its input is a device's and never SendInput's
// injected input, which some apps watch for and refuse. It never places
// the cursor itself and types text by pasting it or by the keys of the
// layout. The session calls it from one goroutine, in order.
type hidInjector struct {
	mu  sync.Mutex
	dev hidSubmitter

	kbd hidKeyboard
	// buttons are the buttons the relative mouse holds; the absolute one
	// only places the pointer, so a press never moves between the two.
	buttons      server.Buttons
	wheelX       int // 120ths of a notch not yet scrolled
	wheelY       int
	lastWakeTime time.Time
	// lastReport is the ID of the report last sent, at lastSent.
	lastReport byte
	lastSent   time.Time

	// Hooks for unit tests; nil uses Windows'.
	screenSizeFn   func() (int, int)
	cursorHiddenFn func() bool
	pasteFn        func(text string, keys func()) error
	keyOfFn        func(r rune) (Usage, Modifiers, bool)
	sendSASFn      func() error
	nowFn          func() time.Time
	sleepFn        func(time.Duration)

	placer
}

type hidSubmitter interface{ submit([]byte) error }

var (
	_ server.SASInjector          = (*hidInjector)(nil)
	_ server.PointerDeltaInjector = (*hidInjector)(nil)
	_ server.ReleaseInjector      = (*hidInjector)(nil)
)

func (in *hidInjector) now() time.Time {
	if in.nowFn != nil {
		return in.nowFn()
	}
	return time.Now()
}

// send hands reports to the driver, waking the display at most once a
// second as a device's input would.
func (in *hidInjector) send(reports []byte) {
	if now := in.now(); in.lastWakeTime.IsZero() || now.Sub(in.lastWakeTime) >= wakeDisplayInterval {
		in.lastWakeTime = now
		if in.nowFn == nil {
			windows.WakeDisplay()
		}
	}
	for _, run := range reportRuns(reports) {
		if run[0] != in.lastReport {
			if wait := collectionGap - in.now().Sub(in.lastSent); wait > 0 {
				in.sleep(wait)
			}
		}
		_ = in.dev.submit(run)
		in.lastReport, in.lastSent = run[0], in.now()
	}
}

func (in *hidInjector) sleep(d time.Duration) {
	if in.sleepFn != nil {
		in.sleepFn(d)
		return
	}
	time.Sleep(d)
}

func (in *hidInjector) screenSize() (int, int) {
	if in.screenSizeFn != nil {
		return in.screenSizeFn()
	}
	return windows.ScreenSize()
}

func (in *hidInjector) cursorHidden() bool {
	if in.cursorHiddenFn != nil {
		return in.cursorHiddenFn()
	}
	return cursorHidden()
}

// Key presses or releases usage on the keyboard, whose report the server's
// layout reads as it does a keyboard's.
func (in *hidInjector) Key(usage Usage, down bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.kbd.set(usage, down) {
		in.send(in.kbd.report(nil))
	}
}

// Pointer places the absolute mouse at a pixel of the picture, on the
// display it shows, then presses and releases the buttons that changed there on the relative
// mouse, in one write, so the clicks land where it moved.
func (in *hidInjector) Pointer(x, y int, pressed server.Buttons) {
	in.mu.Lock()
	defer in.mu.Unlock()
	var b []byte
	if in.cursorHidden() {
		// As a mouse's motion does, a step wakes a vanished or suppressed
		// cursor before it lands.
		b = pointerReport(b, reportRelative, in.buttons, 1, 0, 0, 0)
	}
	px, py, w, h, _, _, _ := in.place(x, y, in.screenSize)
	b = pointerReport(b, reportAbsolute, 0, hidAbsolute(px, w), hidAbsolute(py, h), 0, 0)
	if pressed != in.buttons {
		b = pointerReport(b, reportRelative, pressed, 0, 0, 0, 0)
		in.buttons = pressed
	}
	in.send(b)
}

// PointerDelta moves the relative mouse by dx, dy, which raw input reads as
// a mouse's motion, then presses and releases the buttons that changed.
func (in *hidInjector) PointerDelta(dx, dy int, pressed server.Buttons) {
	in.mu.Lock()
	defer in.mu.Unlock()
	b := relativeReports(nil, dx, dy, in.buttons, pressed)
	in.buttons = pressed
	in.send(b)
}

// Wheel scrolls the relative mouse by whole notches, keeping parts of one
// for the next turn.
func (in *hidInjector) Wheel(dx, dy int) {
	in.mu.Lock()
	defer in.mu.Unlock()
	nx, ny := wheelNotches(&in.wheelX, dx), wheelNotches(&in.wheelY, dy)
	if nx != 0 || ny != 0 {
		in.send(wheelReports(nil, nx, ny, in.buttons))
	}
}

// ReleaseAll lets go of every button and key the injector holds.
func (in *hidInjector) ReleaseAll() {
	in.mu.Lock()
	defer in.mu.Unlock()
	var b []byte
	if in.buttons != 0 {
		b = pointerReport(b, reportRelative, 0, 0, 0, 0, 0)
		in.buttons = 0
	}
	if in.kbd != (hidKeyboard{}) {
		in.kbd = hidKeyboard{}
		b = in.kbd.report(b)
	}
	if len(b) > 0 {
		in.send(b)
	}
}

// SendSAS asks Windows for the Secure Attention Sequence, or presses
// Ctrl+Alt+Del, which Windows takes from a keyboard, when policy refuses
// software's.
func (in *hidInjector) SendSAS() {
	send := windows.SendSAS
	if in.sendSASFn != nil {
		send = in.sendSASFn
	}
	if send() == nil {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.send(in.chord(nil, modBit(KeyLeftCtrl)|modBit(KeyLeftAlt), KeyDelete))
}

// chord appends the reports pressing usage with exactly mods held, then
// releasing it and putting back the modifiers held before.
func (in *hidInjector) chord(b []byte, mods Modifiers, usage Usage) []byte {
	k := in.kbd
	k.mods = mods
	b = k.report(b)
	k.set(usage, true)
	b = k.report(b)
	k.set(usage, false)
	b = k.report(b)
	return in.kbd.report(b)
}

// Text pastes text through the clipboard, which an input method leaves
// alone, and types line breaks and tabs as their keys, as a keyboard's
// would end a line or move on. Where the clipboard is out of reach, as on
// the secure desktop, it types the characters the layout has keys for.
func (in *hidInjector) Text(text string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, seg := range textSegments(text) {
		if seg.key != 0 {
			in.send(in.chord(nil, in.kbd.mods, seg.key))
			continue
		}
		if in.paste(seg.text) != nil {
			in.typeRunes(seg.text)
		}
	}
}

// paste puts text on the clipboard and presses Ctrl+V.
func (in *hidInjector) paste(text string) error {
	paste := clipboard.Paste
	if in.pasteFn != nil {
		paste = in.pasteFn
	}
	return paste(text, func() { in.send(in.chord(nil, modBit(KeyLeftCtrl), KeyV)) })
}

// typeRunes presses the keys typing text on the layout of the window that
// takes input, skipping characters it has no key for.
func (in *hidInjector) typeRunes(text string) {
	keyOf := layoutKey
	if in.keyOfFn != nil {
		keyOf = in.keyOfFn
	}
	var b []byte
	for _, r := range text {
		if usage, mods, ok := keyOf(r); ok {
			b = in.chord(b, mods, usage)
		}
	}
	if len(b) > 0 {
		in.send(b)
	}
}

// modBit returns the modifier usage u's bit.
func modBit(u Usage) Modifiers {
	var m Modifiers
	m.Update(u, true)
	return m
}

// scanUsages maps the scan codes of winKeys back to their usages.
var scanUsages = func() map[uint16]Usage {
	m := make(map[uint16]Usage, len(winKeys))
	for u, scan := range winKeys {
		if u != KeyNonUSHash {
			m[scan] = u
		}
	}
	return m
}()

// layoutKey returns the key and modifiers that type r on the keyboard
// layout of the window taking input.
func layoutKey(r rune) (Usage, Modifiers, bool) {
	if r > 0xFFFF {
		return 0, 0, false
	}
	var tid uintptr
	if hwnd, _, _ := getForegroundWindow.Call(); hwnd != 0 {
		tid, _, _ = getWindowThreadProcessId.Call(hwnd, 0)
	}
	hkl, _, _ := getKeyboardLayout.Call(tid)
	res, _, _ := vkKeyScanEx.Call(uintptr(r), hkl)
	if int16(res) == -1 {
		return 0, 0, false
	}
	const vkToScanEx = 4 // MAPVK_VK_TO_VSC_EX
	scan, _, _ := mapVirtualKeyEx.Call(res&0xFF, vkToScanEx, hkl)
	usage, ok := scanUsages[uint16(scan)]
	if !ok {
		return 0, 0, false
	}
	var mods Modifiers
	if res&0x100 != 0 {
		mods |= modBit(KeyLeftShift)
	}
	if res&0x200 != 0 {
		mods |= modBit(KeyLeftCtrl)
	}
	if res&0x400 != 0 {
		mods |= modBit(KeyLeftAlt)
	}
	return usage, mods, true
}
