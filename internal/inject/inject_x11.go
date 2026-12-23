//go:build linux && !android

package inject

import (
	"slices"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/x11"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// X11's pointer buttons, in server.Buttons' order: left, right, middle,
// back and forward.
var xButtons = [...]byte{1, 3, 2, 8, 9}

// X11's wheel buttons: up, down, left and right.
const (
	xWheelUp    = 4
	xWheelDown  = 5
	xWheelLeft  = 6
	xWheelRight = 7
)

var (
	// mapSettle is how long typing text waits after remapping key codes,
	// for clients to have read the keymap before its keys, and after its
	// keys, for clients to have read them before the next remapping.
	mapSettle = 30 * time.Millisecond
	// mapRestore is how long after the last text its key codes go back to
	// what they were.
	mapRestore = time.Second
)

// maxSpareKeys is how many key codes text borrows, which must leave the
// keyboard's own alone: those without keysyms, else the highest.
const maxSpareKeys = 32

var (
	_ server.PointerDeltaInjector = (*xInjector)(nil)
	_ server.ReleaseInjector      = (*xInjector)(nil)
)

// xInjector injects input into the X11 display through XTEST. Keys are
// evdev's key codes plus 8, as Xorg's evdev and libinput drivers and Xvfb
// number them, so they type as the server's layout does. Text maps its
// characters' keysyms onto spare key codes for as long as it types them.
// The session calls it from one goroutine, in order; the connection's
// goroutine marks the primary area stale as it changes.
type xInjector struct {
	conn *x11.Conn

	keys           held
	buttons        server.Buttons
	wheelX, wheelY int

	mu    sync.Mutex
	area  x11.Area
	stale bool

	// tmu guards text's key codes, which a timer restores. It is apart from
	// mu, which the connection's goroutine takes, as text waits for it.
	tmu sync.Mutex
	// borrowed holds the keysyms of the key codes text remapped, which go
	// back once restore runs.
	borrowed map[byte][]uint32
	perCode  int
	restore  *time.Timer
}

// NewX11 returns the injector into this X11 display.
func NewX11() (server.Injector, error) {
	conn, err := x11.Connect()
	if err != nil {
		return nil, err
	}
	in, err := setupX11(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return in, nil
}

func setupX11(conn *x11.Conn) (*xInjector, error) {
	if _, err := conn.Init(x11.XTest); err != nil {
		return nil, err
	}
	in := &xInjector{conn: conn, stale: true}
	conn.OnEvent(func(e x11.Event) {
		if conn.AreaChanged(e) {
			in.mu.Lock()
			in.stale = true
			in.mu.Unlock()
		}
	})
	if err := conn.WatchArea(); err != nil {
		return nil, err
	}
	// A screen locker or a menu grabbing the server must not hold input up.
	conn.Impervious()
	return in, conn.Sync()
}

// primary returns the primary area, finding it again once it changed.
func (in *xInjector) primary() x11.Area {
	in.mu.Lock()
	stale := in.stale
	in.stale = false
	in.mu.Unlock()
	if stale {
		if a, err := in.conn.PrimaryArea(); err == nil {
			in.area = a
		} else {
			in.mu.Lock()
			in.stale = true
			in.mu.Unlock()
		}
	}
	return in.area
}

// Key presses or releases the key.
func (in *xInjector) Key(usage Usage, down bool) {
	code, ok := evdevKeys[usage]
	if !ok || code+8 > 255 {
		return
	}
	in.keys.update(usage, down)
	typ := byte(x11.KeyRelease)
	if down {
		typ = x11.KeyPress
	}
	in.conn.FakeInput(typ, byte(code+8), 0, 0)
}

// Pointer moves the pointer to a pixel of the primary area, the picture,
// and presses and releases the buttons that changed there.
func (in *xInjector) Pointer(x, y int, pressed server.Buttons) {
	if a := in.primary(); a.Width > 0 && a.Height > 0 {
		x, y = max(0, min(x, a.Width-1)), max(0, min(y, a.Height-1))
		in.conn.FakeInput(x11.MotionNotify, 0, a.X+x, a.Y+y)
	}
	in.buttonChanges(pressed)
}

// PointerDelta moves the pointer by dx, dy as a mouse does, which clients
// reading raw motion see too, then presses and releases the buttons that
// changed.
func (in *xInjector) PointerDelta(dx, dy int, pressed server.Buttons) {
	for dx != 0 || dy != 0 {
		// A fake motion moves by at most a 16-bit coordinate.
		sx, sy := max(-0x7FFF, min(dx, 0x7FFF)), max(-0x7FFF, min(dy, 0x7FFF))
		in.conn.FakeInput(x11.MotionNotify, 1, sx, sy)
		dx, dy = dx-sx, dy-sy
	}
	in.buttonChanges(pressed)
}

// buttonChanges presses and releases the buttons from in.buttons to pressed.
func (in *xInjector) buttonChanges(pressed server.Buttons) {
	changed := pressed ^ in.buttons
	for i, button := range xButtons {
		b := server.Buttons(1) << i
		if changed&b == 0 {
			continue
		}
		typ := byte(x11.ButtonRelease)
		if pressed&b != 0 {
			typ = x11.ButtonPress
		}
		in.conn.FakeInput(typ, button, 0, 0)
	}
	in.buttons = pressed
}

// Wheel scrolls by 120ths of a notch, clicking X11's wheel buttons once a
// notch adds up.
func (in *xInjector) Wheel(dx, dy int) {
	in.notches(dy, &in.wheelY, xWheelUp, xWheelDown)
	in.notches(dx, &in.wheelX, xWheelRight, xWheelLeft)
}

// notches adds v to acc and clicks positive or negative once for each
// whole notch.
func (in *xInjector) notches(v int, acc *int, positive, negative byte) {
	*acc += v
	n := *acc / 120
	*acc -= n * 120
	button := positive
	if n < 0 {
		button, n = negative, -n
	}
	for range n {
		in.conn.FakeInput(x11.ButtonPress, button, 0, 0)
		in.conn.FakeInput(x11.ButtonRelease, button, 0, 0)
	}
}

// ReleaseAll releases the buttons and then the keys still held, newest
// first, which the server would otherwise keep down after the session.
func (in *xInjector) ReleaseAll() {
	in.buttonChanges(0)
	for _, usage := range in.keys.release() {
		in.Key(usage, false)
	}
}

// Text types text by mapping its characters' keysyms onto spare key codes,
// as many at a time as there are, and pressing them.
func (in *xInjector) Text(text string) {
	var syms []uint32
	for _, r := range text {
		if sym := runeKeysym(r); sym != 0 {
			syms = append(syms, sym)
		}
	}
	if len(syms) == 0 {
		return
	}
	in.tmu.Lock()
	defer in.tmu.Unlock()
	if in.restore != nil {
		in.restore.Stop()
	}
	spare, err := in.spareCodes()
	if err != nil || len(spare) == 0 {
		return
	}
	for len(syms) > 0 {
		// Each character of a batch has a key code of its own.
		codes := map[uint32]byte{}
		n := 0
		for n < len(syms) {
			if _, ok := codes[syms[n]]; !ok {
				if len(codes) == len(spare) {
					break
				}
				code := spare[len(codes)]
				codes[syms[n]] = code
				row := make([]uint32, in.perCode)
				row[0], row[1] = syms[n], syms[n]
				in.conn.ChangeKeyboardMapping(int(code), in.perCode, row)
			}
			n++
		}
		in.conn.Sync()
		time.Sleep(mapSettle)
		for _, sym := range syms[:n] {
			in.conn.FakeInput(x11.KeyPress, codes[sym], 0, 0)
			in.conn.FakeInput(x11.KeyRelease, codes[sym], 0, 0)
		}
		in.conn.Sync()
		syms = syms[n:]
		if len(syms) > 0 {
			time.Sleep(mapSettle)
		}
	}
	in.restore = time.AfterFunc(mapRestore, in.restoreKeys)
}

// spareCodes returns key codes text may remap, remembering what they hold
// first: those it remapped already and those without keysyms, else the
// highest. in.tmu is held.
func (in *xInjector) spareCodes() ([]byte, error) {
	setup := in.conn.Setup()
	first, last := int(setup.MinKeycode), int(setup.MaxKeycode)
	perCode, syms, err := in.conn.KeyboardMapping(first, last-first+1)
	if err != nil {
		return nil, err
	}
	if in.borrowed == nil {
		in.borrowed = map[byte][]uint32{}
	}
	if perCode < 2 {
		perCode = 2
	}
	in.perCode = perCode
	var spare []byte
	row := func(code int) []uint32 {
		i := (code - first) * perCode
		if i+perCode > len(syms) || perCode == 0 {
			return nil
		}
		return syms[i : i+perCode]
	}
	for code := range in.borrowed {
		spare = append(spare, code)
	}
	for code := last; code >= first && len(spare) < maxSpareKeys; code-- {
		if _, ok := in.borrowed[byte(code)]; ok {
			continue
		}
		r := row(code)
		if r != nil && !slices.ContainsFunc(r, func(s uint32) bool { return s != 0 }) {
			in.borrowed[byte(code)] = slices.Clone(r)
			spare = append(spare, byte(code))
		}
	}
	for code := last; code >= first && len(spare) < 4; code-- {
		if _, ok := in.borrowed[byte(code)]; !ok {
			in.borrowed[byte(code)] = slices.Clone(row(code))
			spare = append(spare, byte(code))
		}
	}
	slices.Sort(spare)
	return spare, nil
}

// restoreKeys sets the key codes text remapped back as they were.
func (in *xInjector) restoreKeys() {
	in.tmu.Lock()
	defer in.tmu.Unlock()
	for code, syms := range in.borrowed {
		row := make([]uint32, max(in.perCode, len(syms)))
		copy(row, syms)
		in.conn.ChangeKeyboardMapping(int(code), len(row), row)
	}
	in.borrowed = nil
	in.restore = nil
}

// runeKeysym returns the keysym typing r: Latin-1's own, else Unicode's,
// or 0 for a control character that types nothing.
func runeKeysym(r rune) uint32 {
	switch r {
	case '\n', '\r':
		return 0xFF0D // Return
	case '\t':
		return 0xFF09 // Tab
	case '\b':
		return 0xFF08 // BackSpace
	}
	switch {
	case r < 0x20 || r >= 0x7F && r < 0xA0 || r > 0x10FFFF:
		return 0
	case r < 0x100:
		return uint32(r)
	}
	return 0x01000000 | uint32(r)
}
