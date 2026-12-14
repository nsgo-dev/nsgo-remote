package inject

import (
	"strings"
	"unicode/utf16"
	"unsafe"

	"github.com/oneo-me/nsgo-remote/internal/windows"
	"github.com/oneo-me/nsgo-remote/server"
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

// winInjector injects through SendInput. Windows keeps the state of the
// keys and buttons it injects, and counts double clicks, as it does a real
// keyboard's and mouse's. The session calls it from one goroutine, in
// order.
type winInjector struct {
	buttons server.Buttons
}

// New returns the injector into this session, which must have the signed-in
// user's desktop.
func New() (server.Injector, error) {
	if err := windows.Load(); err != nil {
		return nil, err
	}
	if err := sendInput.Find(); err != nil {
		return nil, err
	}
	return &winInjector{}, nil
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
	var flags uint32
	if !down {
		flags = keyUp
	}
	if vk, ok := winVirtualKeys[usage]; ok {
		if usage == KeyNumLock {
			flags |= keyExtended
		}
		send(key(vk, 0, flags))
		return
	}
	scan, ok := winKeys[usage]
	if !ok {
		return
	}
	flags |= keyScanCode
	if scan&extended != 0 {
		flags |= keyExtended
	}
	send(key(0, scan&0xFF, flags))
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
	send(inputs...)
}

// Pointer moves the pointer to a pixel of the primary monitor, the picture,
// and presses and releases the buttons that changed there, in one batch so
// nothing comes between the move and the clicks.
func (in *winInjector) Pointer(x, y int, pressed server.Buttons) {
	w, h := windows.ScreenSize()
	inputs := pointerInputs(x, y, w, h, in.buttons, pressed, cursorHidden())
	in.buttons = pressed
	if send(inputs...) == 0 {
		if w > 0 {
			x = max(0, min(x, w-1))
		}
		if h > 0 {
			y = max(0, min(y, h-1))
		}
		setCursorPos.Call(uintptr(x), uintptr(y))
	}
}

// pointerInputs builds the SendInput batch for moving to (x, y) on a w×h
// screen and applying button changes. When wakeCursor is true, a 1-pixel
// relative move precedes the absolute move so Windows unhides a vanished or
// suppressed cursor before landing on (x, y).
func pointerInputs(x, y, w, h int, prev, pressed server.Buttons, wakeCursor bool) []input {
	inputs := make([]input, 0, 2+len(buttonFlags))
	if wakeCursor {
		inputs = append(inputs, mouse(mouseInput{dx: 1, dy: 0, flags: mouseMove}))
	}
	inputs = append(inputs, mouse(mouseInput{dx: absolute(x, w), dy: absolute(y, h), flags: mouseMove | mouseAbsolute}))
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
	send(inputs...)
}
