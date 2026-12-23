package inject

import (
	"sync"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// RemoteDesktop takes input for a desktop portal's remote desktop session,
// as its RemoteDesktop interface's notifications do. Positions are in the
// picture's pixels; keys and buttons are evdev's codes. It drops input while
// no session runs.
type RemoteDesktop interface {
	PointerMotionAbsolute(x, y float64)
	PointerMotion(dx, dy float64)
	PointerButton(button int32, pressed bool)
	// PointerAxisDiscrete scrolls steps notches on axis, 0 vertical and 1
	// horizontal, positive down and right.
	PointerAxisDiscrete(axis uint32, steps int32)
	KeyboardKeycode(code int32, pressed bool)
	KeyboardKeysym(sym int32, pressed bool)
}

var (
	_ server.PointerDeltaInjector = (*portalInjector)(nil)
	_ server.ReleaseInjector      = (*portalInjector)(nil)
)

// portalInjector injects through a desktop portal, which takes evdev's key
// codes and types them as the desktop's own layout does.
type portalInjector struct {
	rd RemoteDesktop

	mu             sync.Mutex
	keys           held
	buttons        server.Buttons
	wheelX, wheelY int
}

// NewPortal returns an injector through a desktop portal's remote desktop.
func NewPortal(rd RemoteDesktop) server.Injector { return &portalInjector{rd: rd} }

func (in *portalInjector) Key(usage Usage, down bool) {
	code, ok := evdevKeys[usage]
	if !ok {
		return
	}
	in.mu.Lock()
	in.keys.update(usage, down)
	in.mu.Unlock()
	in.rd.KeyboardKeycode(int32(code), down)
}

// Text types each character by its keysym, which the desktop finds a key
// for in its keymap.
func (in *portalInjector) Text(text string) {
	for _, r := range text {
		sym, ok := textKeysym(r)
		if !ok {
			continue
		}
		in.rd.KeyboardKeysym(sym, true)
		in.rd.KeyboardKeysym(sym, false)
	}
}

// textKeysym returns the X keysym typing r: the keys a control character
// names, Latin-1 by its code and the rest as Unicode keysyms.
func textKeysym(r rune) (int32, bool) {
	switch r {
	case '\n', '\r':
		return 0xff0d, true // Return
	case '\t':
		return 0xff09, true // Tab
	case '\b':
		return 0xff08, true // BackSpace
	}
	switch {
	case r < 0x20 || r >= 0x7F && r < 0xA0 || r > 0x10FFFF:
		return 0, false
	case r < 0x100:
		return int32(r), true
	}
	return 0x01000000 | int32(r), true
}

func (in *portalInjector) Pointer(x, y int, pressed server.Buttons) {
	in.rd.PointerMotionAbsolute(float64(max(0, x)), float64(max(0, y)))
	in.buttonChanges(pressed)
}

func (in *portalInjector) PointerDelta(dx, dy int, pressed server.Buttons) {
	if dx != 0 || dy != 0 {
		in.rd.PointerMotion(float64(dx), float64(dy))
	}
	in.buttonChanges(pressed)
}

// buttonChanges presses and releases the buttons from in.buttons to pressed.
func (in *portalInjector) buttonChanges(pressed server.Buttons) {
	in.mu.Lock()
	changed := pressed ^ in.buttons
	in.buttons = pressed
	in.mu.Unlock()
	for i, button := range evdevButtons {
		if b := server.Buttons(1) << i; changed&b != 0 {
			in.rd.PointerButton(int32(button), pressed&b != 0)
		}
	}
}

// Wheel scrolls whole notches once 120ths of one add up to them. The portal
// scrolls down for positive steps, so a positive dy, up, is negated.
func (in *portalInjector) Wheel(dx, dy int) {
	in.mu.Lock()
	in.wheelY -= dy
	in.wheelX += dx
	ny, nx := in.wheelY/120, in.wheelX/120
	in.wheelY -= ny * 120
	in.wheelX -= nx * 120
	in.mu.Unlock()
	if ny != 0 {
		in.rd.PointerAxisDiscrete(0, int32(ny))
	}
	if nx != 0 {
		in.rd.PointerAxisDiscrete(1, int32(nx))
	}
}

// ReleaseAll releases the buttons and then the keys still held, newest
// first.
func (in *portalInjector) ReleaseAll() {
	in.buttonChanges(0)
	in.mu.Lock()
	keys := in.keys.release()
	in.mu.Unlock()
	for _, usage := range keys {
		in.Key(usage, false)
	}
}
