package inject

import (
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/windows"
	"github.com/nsgo-dev/nsgo-remote/server"
)

var (
	sendInput     = windows.User32.NewProc("SendInput")
	getCursorInfo = windows.User32.NewProc("GetCursorInfo")
	setCursorPos  = windows.User32.NewProc("SetCursorPos")
)

// INPUT's type, and the KEYBDINPUT and MOUSEINPUT flags of WinUser.h.
const (
	inputMouse, inputKeyboard = 0, 1

	keyExtended, keyUp, keyUnicode, keyScanCode = 0x1, 0x2, 0x4, 0x8

	mouseMove, mouseAbsolute = 0x1, 0x8000
	mouseVirtualDesk         = 0x4000
	mouseWheel, mouseHWheel  = 0x800, 0x1000
	mouseXDown, mouseXUp     = 0x80, 0x100
	xButton1, xButton2       = 1, 2
	leftDown, leftUp         = 0x2, 0x4
	rightDown, rightUp       = 0x8, 0x10
	middleDown, middleUp     = 0x20, 0x40

	cursorShowing = 0x1 // CURSOR_SHOWING
)

// cursorInfo is CURSORINFO.
type cursorInfo struct {
	size   uint32
	flags  uint32
	cursor uintptr
	x, y   int32
}

// mouseInput is MOUSEINPUT, the largest of INPUT's union.
type mouseInput struct {
	dx, dy                 int32
	data, flags, timestamp uint32
	extra                  uintptr
}

// keyInput is KEYBDINPUT, laid over mouseInput's memory.
type keyInput struct {
	vk, scan         uint16
	flags, timestamp uint32
	extra            uintptr
}

type input struct {
	kind uint32
	mi   mouseInput
}

func key(vk, scan uint16, flags uint32) input {
	in := input{kind: inputKeyboard}
	*(*keyInput)(unsafe.Pointer(&in.mi)) = keyInput{vk: vk, scan: scan, flags: flags}
	return in
}

func mouse(mi mouseInput) input { return input{kind: inputMouse, mi: mi} }

// buttonFlags are each button's press and release flags and mouseData, in
// server.Buttons' order.
var buttonFlags = [...]struct {
	button   server.Buttons
	down, up uint32
	data     uint32
}{
	{server.ButtonLeft, leftDown, leftUp, 0},
	{server.ButtonRight, rightDown, rightUp, 0},
	{server.ButtonMiddle, middleDown, middleUp, 0},
	{server.ButtonBack, mouseXDown, mouseXUp, xButton1},
	{server.ButtonForward, mouseXDown, mouseXUp, xButton2},
}

const (
	desktopCheckInterval = 100 * time.Millisecond
	wakeDisplayInterval  = time.Second
)

// winInjector injects through SendInput on a dedicated locked OS thread so
// SetThreadDesktop keeps input targeting the active desktop (Default or
// Winlogon). Windows keeps the state of the keys and buttons it injects, and
// counts double clicks, as it does a real keyboard's and mouse's. The session
// calls it from one goroutine, in order.
type winInjector struct {
	buttons server.Buttons
	keys    held

	workerOnce sync.Once
	worker     *windows.DesktopThread

	lastDeskCheck time.Time
	lastWake      time.Time

	// Hooks for unit tests; nil uses the Win32 calls.
	attachDesktopFn func() (string, bool, error)
	wakeDisplayFn   func()
	sendSASFn       func() error
	sendInputFn     func(...input) uint32
	cursorHiddenFn  func() bool
	screenSizeFn    func() (int, int)
	setCursorPosFn  func(x, y int)
	nowFn           func() time.Time

	placer
}

var (
	_ server.SASInjector          = (*winInjector)(nil)
	_ server.PointerDeltaInjector = (*winInjector)(nil)
	_ server.ReleaseInjector      = (*winInjector)(nil)
)

// New returns the injector into this session, which must have the signed-in
// user's desktop: through NSGo Remote's HID driver when it is installed and
// this process, elevated, may open it, and through SendInput otherwise.
func New() (server.Injector, error) {
	if err := windows.Load(); err != nil {
		return nil, err
	}
	if dev, err := openHIDDevice(); err == nil {
		return &hidInjector{dev: dev}, nil
	}
	if err := sendInput.Find(); err != nil {
		return nil, err
	}
	return &winInjector{}, nil
}

// NewShown returns the injector as New does, placing the pointer on what sel
// shows.
func NewShown(sel *display.Selector) (server.Injector, error) {
	in, err := New()
	if err != nil {
		return nil, err
	}
	switch in := in.(type) {
	case *hidInjector:
		in.sel = sel
	case *winInjector:
		in.sel = sel
	}
	return in, nil
}

func (in *winInjector) do(fn func()) {
	in.workerOnce.Do(func() {
		in.worker = windows.NewDesktopThread()
	})
	in.worker.Do(fn)
}

func (in *winInjector) close() {
	if in.worker != nil {
		in.worker.Stop()
	}
}

func (in *winInjector) now() time.Time {
	if in.nowFn != nil {
		return in.nowFn()
	}
	return time.Now()
}

func (in *winInjector) attachDesktop() (string, bool, error) {
	if in.attachDesktopFn != nil {
		return in.attachDesktopFn()
	}
	return windows.AttachInputDesktop()
}

func (in *winInjector) wakeDisplay() {
	if in.wakeDisplayFn != nil {
		in.wakeDisplayFn()
		return
	}
	windows.WakeDisplay()
}

func (in *winInjector) sendSAS() error {
	if in.sendSASFn != nil {
		return in.sendSASFn()
	}
	return windows.SendSAS()
}

func (in *winInjector) send(inputs ...input) uint32 {
	if in.sendInputFn != nil {
		return in.sendInputFn(inputs...)
	}
	return send(inputs...)
}

func (in *winInjector) cursorHidden() bool {
	if in.cursorHiddenFn != nil {
		return in.cursorHiddenFn()
	}
	return cursorHidden()
}

func (in *winInjector) screenSize() (int, int) {
	if in.screenSizeFn != nil {
		return in.screenSizeFn()
	}
	return windows.ScreenSize()
}

func (in *winInjector) setCursorPos(x, y int) {
	if in.setCursorPosFn != nil {
		in.setCursorPosFn(x, y)
		return
	}
	setCursorPos.Call(uintptr(x), uintptr(y))
}

func (in *winInjector) prepare(forceDesktop bool) {
	now := in.now()
	if in.lastWake.IsZero() || now.Sub(in.lastWake) >= wakeDisplayInterval {
		in.lastWake = now
		in.wakeDisplay()
	}
	if forceDesktop || in.lastDeskCheck.IsZero() || now.Sub(in.lastDeskCheck) >= desktopCheckInterval {
		in.lastDeskCheck = now
		_, _, _ = in.attachDesktop()
	}
}

func (in *winInjector) sendWithRetry(inputs ...input) uint32 {
	if n := in.send(inputs...); n != 0 || len(inputs) == 0 {
		return n
	}
	in.lastDeskCheck = in.now()
	if _, changed, _ := in.attachDesktop(); changed {
		return in.send(inputs...)
	}
	return 0
}

func send(inputs ...input) uint32 {
	if len(inputs) == 0 {
		return 0
	}
	r, _, _ := sendInput.Call(uintptr(len(inputs)), uintptr(unsafe.Pointer(&inputs[0])), unsafe.Sizeof(inputs[0]))
	return uint32(r)
}

func cursorHidden() bool {
	info := cursorInfo{size: uint32(unsafe.Sizeof(cursorInfo{}))}
	r, _, _ := getCursorInfo.Call(uintptr(unsafe.Pointer(&info)))
	return r != 0 && info.flags&cursorShowing == 0
}

// Key sends the key's scan code, so the server's layout gives it meaning as
// a keyboard's key would.
func (in *winInjector) Key(usage Usage, down bool) {
	in.keys.update(usage, down)
	var flags uint32
	if !down {
		flags = keyUp
	}
	var ev input
	if vk, ok := winVirtualKeys[usage]; ok {
		if usage == KeyNumLock {
			flags |= keyExtended
		}
		ev = key(vk, 0, flags)
	} else {
		scan, ok := winKeys[usage]
		if !ok {
			return
		}
		flags |= keyScanCode
		if scan&extended != 0 {
			flags |= keyExtended
		}
		ev = key(0, scan&0xFF, flags)
	}
	in.do(func() {
		in.prepare(true)
		in.sendWithRetry(ev)
	})
}

// Text sends text as UTF-16 units, which Windows hands apps as characters
// of no key, a surrogate pair as two. A line ends in a carriage return, the
// character Enter types in Windows.
func (in *winInjector) Text(text string) {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\r"), "\n", "\r")
	units := utf16.Encode([]rune(text))
	inputs := make([]input, 0, 2*len(units))
	for _, u := range units {
		inputs = append(inputs, key(0, u, keyUnicode), key(0, u, keyUnicode|keyUp))
	}
	in.do(func() {
		in.prepare(true)
		in.sendWithRetry(inputs...)
	})
}

// Pointer moves the pointer to a pixel of the picture, on the display it
// shows, and presses and releases the buttons that changed there, in one
// batch so nothing comes between the move and the clicks.
func (in *winInjector) Pointer(x, y int, pressed server.Buttons) {
	in.do(func() {
		in.prepare(pressed != in.buttons)
		px, py, w, h, ox, oy, virtual := in.place(x, y, in.screenSize)
		inputs := pointerInputs(px, py, w, h, in.buttons, pressed, in.cursorHidden(), virtual)
		in.buttons = pressed
		if in.sendWithRetry(inputs...) == 0 {
			if w > 0 {
				px = max(0, min(px, w-1))
			}
			if h > 0 {
				py = max(0, min(py, h-1))
			}
			in.setCursorPos(ox+px, oy+py)
		}
	})
}

// pointerInputs builds the SendInput batch for moving to (x, y) on a w×h
// screen, the virtual desktop when virtual says so, and applying button
// changes. When wakeCursor is true, a 1-pixel relative move precedes the
// absolute move so Windows unhides a vanished or suppressed cursor before
// landing on (x, y).
func pointerInputs(x, y, w, h int, prev, pressed server.Buttons, wakeCursor, virtual bool) []input {
	inputs := make([]input, 0, 2+len(buttonFlags))
	if wakeCursor {
		inputs = append(inputs, mouse(mouseInput{dx: 1, dy: 0, flags: mouseMove}))
	}
	flags := uint32(mouseMove | mouseAbsolute)
	if virtual {
		flags |= mouseVirtualDesk
	}
	inputs = append(inputs, mouse(mouseInput{dx: absolute(x, w), dy: absolute(y, h), flags: flags}))
	return buttonInputs(inputs, prev, pressed)
}

// PointerDelta moves the pointer by dx, dy as a mouse does, without
// MOUSEEVENTF_ABSOLUTE, so raw input reads the delta itself rather than the
// distance from where a game warped its hidden cursor, then presses and
// releases the buttons that changed, in one batch.
func (in *winInjector) PointerDelta(dx, dy int, pressed server.Buttons) {
	in.do(func() {
		in.prepare(pressed != in.buttons)
		inputs := deltaInputs(dx, dy, in.buttons, pressed)
		in.buttons = pressed
		in.sendWithRetry(inputs...)
	})
}

// deltaInputs builds the SendInput batch for a relative move of dx, dy and
// the button changes after it. Unlike pointerInputs it never wakes the
// cursor, whose hiding is the game's.
func deltaInputs(dx, dy int, prev, pressed server.Buttons) []input {
	inputs := make([]input, 0, 1+len(buttonFlags))
	if dx != 0 || dy != 0 {
		inputs = append(inputs, mouse(mouseInput{dx: int32(dx), dy: int32(dy), flags: mouseMove}))
	}
	return buttonInputs(inputs, prev, pressed)
}

// buttonInputs appends the presses and releases from prev to pressed.
func buttonInputs(inputs []input, prev, pressed server.Buttons) []input {
	changed := pressed ^ prev
	for _, b := range buttonFlags {
		if changed&b.button == 0 {
			continue
		}
		flags := b.up
		if pressed&b.button != 0 {
			flags = b.down
		}
		inputs = append(inputs, mouse(mouseInput{data: b.data, flags: flags}))
	}
	return inputs
}

// absolute returns the coordinate Windows maps to pixel v of a side size
// pixels long, from 0 to 65535 across it, clamping v to the side. Windows
// takes the coordinate's pixel as v·size/65536 rounded down, so the
// smallest coordinate of pixel v is v·65536/size rounded up.
func absolute(v, size int) int32 {
	if size <= 0 {
		return 0
	}
	v = max(0, min(v, size-1))
	return int32((v*65536 + size - 1) / size)
}

// Wheel scrolls by the protocol's 120ths of a notch, which are Windows'
// own, up and right positive as they are in Windows.
func (in *winInjector) Wheel(dx, dy int) {
	var inputs []input
	if dy != 0 {
		inputs = append(inputs, mouse(mouseInput{data: uint32(int32(dy)), flags: mouseWheel}))
	}
	if dx != 0 {
		inputs = append(inputs, mouse(mouseInput{data: uint32(int32(dx)), flags: mouseHWheel}))
	}
	in.do(func() {
		in.prepare(true)
		in.sendWithRetry(inputs...)
	})
}

// ReleaseAll releases the buttons and then the keys still held, newest
// first, which Windows would otherwise keep down after the session.
func (in *winInjector) ReleaseAll() {
	if in.buttons != 0 {
		in.do(func() {
			in.prepare(true)
			inputs := buttonInputs(nil, in.buttons, 0)
			in.buttons = 0
			in.sendWithRetry(inputs...)
		})
	}
	for _, usage := range in.keys.release() {
		in.Key(usage, false)
	}
}

// SendSAS triggers the Secure Attention Sequence (Ctrl+Alt+Del).
func (in *winInjector) SendSAS() {
	in.do(func() {
		in.prepare(true)
		_ = in.sendSAS()
	})
}
