package inject

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/wayland"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// Requests and events of wl_seat, wl_keyboard, wl_output and wlroots'
// virtual keyboard and pointer protocols, by opcode.
const (
	seatGetKeyboard = 1
	keyboardRelease = 0
	keyboardKeymap  = 0

	outputGeometry = 0
	outputMode     = 1
	outputScale    = 3
	outputName     = 4

	vkCreate    = 0
	vkKeymap    = 0
	vkKey       = 1
	vkModifiers = 2

	vpCreate           = 0
	vpCreateWithOutput = 2
	vpMotion           = 0
	vpMotionAbsolute   = 1
	vpButton           = 2
	vpAxis             = 3
	vpFrame            = 4
	vpAxisSource       = 5
	vpAxisDiscrete     = 7

	keymapXKB      = 1 // wl_keyboard.keymap_format.xkb_v1
	modeCurrent    = 1 // wl_output.mode.current
	axisVertical   = 0
	axisHorizontal = 1
	sourceWheel    = 0
)

// notchDistance is how far a wheel notch scrolls in wl_pointer's units, as
// libinput reports a mouse's.
const notchDistance = 15

var (
	_ server.PointerDeltaInjector = (*wlInjector)(nil)
	_ server.ReleaseInjector      = (*wlInjector)(nil)
)

// fallbackKeymap is the US layout, for a seat that offers no keyboard's.
const fallbackKeymap = `xkb_keymap {
xkb_keycodes { include "evdev+aliases(qwerty)" };
xkb_types { include "complete" };
xkb_compat { include "complete" };
xkb_symbols { include "pc+us+inet(evdev)" };
};
`

// wlInjector drives virtual keyboards and a pointer on the primary output.
// The session calls it from one goroutine, in order; a goroutine reads the
// compositor's events, the output's mode among them.
//
// Keys go through a keyboard on the seat's keymap, so they type as the
// server's layout and options do. Text goes through two more, whose
// keymaps hold its characters: Hyprland passes an input method such as
// fcitx5 a keyboard's keymap only as another keyboard's keys give way to
// it, so text changes the keymap only of the one that typed last.
type wlInjector struct {
	conn     *wayland.Conn
	keyboard uint32
	text     [2]uint32
	last     uint32
	pointer  uint32
	start    time.Time

	keymap []byte
	state  *xkbState
	keys   held

	buttons        server.Buttons
	wheelX, wheelY int

	mu     sync.Mutex
	output *output
	// outputs are every output, and pointers a virtual pointer over each
	// that has had one, by name: the pointer in use is over output, and
	// stays while a button is held.
	outputs  []*output
	pointers map[string]uint32

	// sel, when set, says which output the picture shows, else the
	// primary one; vp, vpVersion and seat make pointers over others.
	sel       *display.Selector
	vp        uint32
	vpVersion uint32
	seat      uint32
}

// output is a wl_output's name, position and picture size, which the
// compositor sends with its current mode.
type output struct {
	id     uint32
	global uint32 // its global's name
	name   string

	x, y, width, height int
	transform           int32
	// scale is the output's pixels in a logical unit, which relative
	// motion counts in.
	scale int
}

func (o *output) size() (int, int) {
	if o.transform%2 == 1 { // rotated by 90 or 270 degrees
		return o.height, o.width
	}
	return o.width, o.height
}

// New returns the injector into this Wayland session, through the wlroots
// virtual keyboard and pointer protocols, with the seat's keymap so keys
// type as the server's layout does.
func New() (server.Injector, error) {
	conn, err := wayland.Connect()
	if err != nil {
		return nil, err
	}
	in, err := setup(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	go func() {
		for conn.Dispatch() == nil {
		}
	}()
	return in, nil
}

func setup(conn *wayland.Conn) (*wlInjector, error) {
	need := map[string]wayland.Global{}
	for _, name := range []string{"wl_seat", "zwp_virtual_keyboard_manager_v1", "zwlr_virtual_pointer_manager_v1"} {
		g, ok := conn.Find(name)
		if !ok {
			return nil, fmt.Errorf("inject: the compositor offers no %s; injection needs a wlroots compositor such as Hyprland or Sway", name)
		}
		need[name] = g
	}
	in := &wlInjector{conn: conn, start: time.Now()}
	seat, seatVersion := conn.Bind(need["wl_seat"], 7, nil)
	var outputs []*output
	for _, g := range conn.Globals() {
		if g.Interface == "wl_output" {
			outputs = append(outputs, in.bindOutput(g))
		}
	}
	kb := conn.NewObject(func(e *wayland.Event) {
		if e.Opcode != keyboardKeymap {
			return
		}
		format, fd, size := e.Uint(), e.FD(), e.Uint()
		data, err := wayland.ReadShared(fd, size)
		if format == keymapXKB && err == nil {
			in.keymap = []byte(strings.TrimRight(string(data), "\x00"))
		}
	})
	conn.Request(seat, seatGetKeyboard, kb)
	if err := conn.Roundtrip(); err != nil {
		return nil, err
	}
	if err := conn.Roundtrip(); err != nil {
		return nil, err
	}
	if seatVersion >= 3 {
		conn.Request(kb, keyboardRelease)
	}
	if len(in.keymap) == 0 {
		in.keymap = []byte(fallbackKeymap)
	}
	var err error
	if in.state, err = newXKBState(in.keymap); err != nil {
		return nil, err
	}
	in.state.key(evdevKeys[KeyNumLock], true)
	in.state.key(evdevKeys[KeyNumLock], false)

	list := make([]wayland.Output, len(outputs))
	for i, o := range outputs {
		list[i] = wayland.Output{Name: o.name, X: o.x, Y: o.y}
	}
	in.mu.Lock()
	if i := wayland.Primary(list); i >= 0 {
		in.output = outputs[i]
	}
	in.mu.Unlock()

	vk, _ := conn.Bind(need["zwp_virtual_keyboard_manager_v1"], 1, nil)
	for _, id := range []*uint32{&in.keyboard, &in.text[0], &in.text[1]} {
		*id = conn.NewObject(nil)
		conn.Request(vk, vkCreate, seat, *id)
	}
	in.vp, in.vpVersion = conn.Bind(need["zwlr_virtual_pointer_manager_v1"], 2, nil)
	in.seat, in.outputs, in.pointers = seat, outputs, map[string]uint32{}
	// Outputs come and go, as a headless one standing in for another does.
	conn.OnGlobal(func(g wayland.Global, added bool) {
		if g.Interface != "wl_output" {
			return
		}
		in.mu.Lock()
		defer in.mu.Unlock()
		if added {
			in.outputs = append(in.outputs, in.bindOutput(g))
			return
		}
		in.outputs = slices.DeleteFunc(in.outputs, func(o *output) bool {
			if o.global != g.Name {
				return false
			}
			delete(in.pointers, o.name)
			if in.output == o {
				in.output = nil // the next pointer goes over an output listed
			}
			return true
		})
	})
	in.pointer = conn.NewObject(nil)
	if in.vpVersion >= 2 && in.output != nil {
		conn.Request(in.vp, vpCreateWithOutput, seat, in.output.id, in.pointer)
		in.pointers[in.output.name] = in.pointer
	} else {
		conn.Request(in.vp, vpCreate, seat, in.pointer)
	}
	if err := in.upload(in.keyboard, in.keymap); err != nil {
		return nil, err
	}
	in.sendModifiers()
	in.last = in.keyboard
	return in, conn.Roundtrip()
}

// bindOutput binds wl_output global g, whose events fill in the output.
func (in *wlInjector) bindOutput(g wayland.Global) *output {
	o := &output{global: g.Name}
	o.id, _ = in.conn.Bind(g, 4, func(e *wayland.Event) { in.onOutput(o, e) })
	return o
}

func (in *wlInjector) onOutput(o *output, e *wayland.Event) {
	in.mu.Lock()
	defer in.mu.Unlock()
	switch e.Opcode {
	case outputGeometry:
		o.x, o.y = int(e.Int()), int(e.Int())
		e.Int()   // physical width
		e.Int()   // physical height
		e.Int()   // subpixel
		e.Bytes() // make
		e.Bytes() // model
		o.transform = e.Int()
	case outputMode:
		if e.Uint()&modeCurrent != 0 {
			o.width, o.height = int(e.Int()), int(e.Int())
		}
	case outputScale:
		o.scale = int(e.Int())
	case outputName:
		o.name = e.String()
	}
}

func (in *wlInjector) time() uint32 { return uint32(time.Since(in.start).Milliseconds()) }

// upload gives virtual keyboard kb keymap, which the compositor sends the
// focused client before the keys that follow.
func (in *wlInjector) upload(kb uint32, keymap []byte) error {
	f, err := wayland.SharedFile(append(keymap, 0))
	if err != nil {
		return err
	}
	defer f.Close()
	return in.conn.Request(kb, vkKeymap, uint32(keymapXKB), wayland.FD(f.Fd()), uint32(len(keymap)+1))
}

// sendModifiers sends the keyboard's modifiers, locks and layout, which a
// virtual keyboard's client keeps.
func (in *wlInjector) sendModifiers() {
	depressed, latched, locked, group := in.state.mods()
	in.conn.Request(in.keyboard, vkModifiers, depressed, latched, locked, group)
}

// Key presses or releases the key. Num Lock starts on, so the keypad types
// digits as on a client that has no Num Lock.
func (in *wlInjector) Key(usage Usage, down bool) {
	code, ok := evdevKeys[usage]
	if !ok {
		return
	}
	in.keys.update(usage, down)
	state := uint32(0)
	if down {
		state = 1
	}
	in.conn.Request(in.keyboard, vkKey, in.time(), code, state)
	in.last = in.keyboard
	if in.state.key(code, down) {
		in.sendModifiers()
	}
}

// maxTextKeys is the most characters a keymap for text holds, keeping its
// key codes within the 255 X11 clients take.
const maxTextKeys = 200

// Text types text through keymaps whose keys are its characters, on
// keyboards without modifiers.
func (in *wlInjector) Text(text string) {
	runes := []rune(text)
	for len(runes) > 0 {
		kb := in.text[0]
		if in.last == kb {
			kb = in.text[1]
		}
		keymap, codes, n := textKeymap(runes)
		if in.upload(kb, keymap) != nil {
			return
		}
		in.conn.Request(kb, vkModifiers, uint32(0), uint32(0), uint32(0), uint32(0))
		for _, r := range runes[:n] {
			if code, ok := codes[r]; ok {
				in.conn.Request(kb, vkKey, in.time(), code, uint32(1))
				in.conn.Request(kb, vkKey, in.time(), code, uint32(0))
			}
		}
		in.last = kb
		runes = runes[n:]
	}
}

// textKeymap returns a keymap for the first n of runes, at most maxTextKeys
// distinct characters, and the evdev key code typing each.
func textKeymap(runes []rune) (keymap []byte, codes map[rune]uint32, n int) {
	codes = map[rune]uint32{}
	var keycodes, symbols strings.Builder
	for n < len(runes) {
		r := runes[n]
		if _, ok := codes[r]; !ok {
			sym := keysym(r)
			if sym != "" {
				if len(codes) == maxTextKeys {
					break
				}
				code := uint32(len(codes) + 1) // XKB's key code 9, evdev's 1
				codes[r] = code
				fmt.Fprintf(&keycodes, "<T%d> = %d;\n", code, code+8)
				fmt.Fprintf(&symbols, "key <T%d> { [ %s ] };\n", code, sym)
			}
		}
		n++
	}
	keymap = fmt.Appendf(nil, `xkb_keymap {
xkb_keycodes "nsgo-remote" {
minimum = 8;
maximum = 255;
%s};
xkb_types "nsgo-remote" { include "complete" };
xkb_compat "nsgo-remote" { include "complete" };
xkb_symbols "nsgo-remote" {
%s};
};
`, keycodes.String(), symbols.String())
	return keymap, codes, n
}

// keysym returns the name of the XKB keysym typing r, or "" for a control
// character that types nothing.
func keysym(r rune) string {
	switch r {
	case '\n', '\r':
		return "Return"
	case '\t':
		return "Tab"
	case '\b':
		return "BackSpace"
	}
	if r < 0x20 || r >= 0x7F && r < 0xA0 || r > 0x10FFFF {
		return ""
	}
	return fmt.Sprintf("U%04X", r)
}

// Pointer moves the pointer to a pixel of the picture, on the output it
// shows, and presses and releases the buttons that changed there.
func (in *wlInjector) Pointer(x, y int, pressed server.Buttons) {
	x, y = in.place(x, y)
	in.mu.Lock()
	w, h := 0, 0
	if in.output != nil {
		w, h = in.output.size()
	}
	in.mu.Unlock()
	if w > 0 && h > 0 {
		x, y = max(0, min(x, w-1)), max(0, min(y, h-1))
		in.conn.Request(in.pointer, vpMotionAbsolute, in.time(), uint32(x), uint32(y), uint32(w), uint32(h))
	}
	in.buttonChanges(pressed)
	in.conn.Request(in.pointer, vpFrame)
}

// NewShown returns the injector as New does, placing the pointer on what
// sel shows.
func NewShown(sel *display.Selector) (server.Injector, error) {
	in, err := New()
	if err != nil {
		return nil, err
	}
	in.(*wlInjector).sel = sel
	return in, nil
}

// place turns the picture's pixel x, y into a pixel of the output a pointer
// is over, moving to a pointer over the output the pixel lies on, unless a
// button is held, when the pixel lands on the held pointer's output's edge.
// Without a selector, the picture is the primary output's.
func (in *wlInjector) place(x, y int) (int, int) {
	if in.sel == nil || in.vpVersion < 2 {
		return x, y
	}
	t, err := in.sel.Target()
	if err != nil {
		return x, y
	}
	i, dx, dy := t.Locate(float64(x), float64(y))
	if i < 0 {
		return x, y
	}
	d := t.Shown[i].Info
	in.mu.Lock()
	cur := in.output
	in.mu.Unlock()
	if cur != nil && cur.name != d.ID && in.buttons != 0 {
		if j := slices.IndexFunc(t.Shown, func(p display.Placed) bool { return p.ID == cur.name }); j >= 0 {
			// Held: the pointer stays, at its output's edge nearest x, y.
			gx, gy := t.ToGlobal(float64(x), float64(y))
			h := t.Shown[j].Info
			return int((gx - h.Bounds.X) * float64(h.Width) / h.Bounds.W), int((gy - h.Bounds.Y) * float64(h.Height) / h.Bounds.H)
		}
	}
	if cur == nil || cur.name != d.ID {
		in.use(d.ID)
	}
	return int(dx), int(dy)
}

// use makes the pointer over output name the one in use, making it the
// first time.
func (in *wlInjector) use(name string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	i := slices.IndexFunc(in.outputs, func(o *output) bool { return o.name == name })
	if i < 0 {
		return
	}
	o := in.outputs[i]
	p, ok := in.pointers[name]
	if !ok {
		p = in.conn.NewObject(nil)
		in.conn.Request(in.vp, vpCreateWithOutput, in.seat, o.id, p)
		in.pointers[name] = p
	}
	in.output, in.pointer = o, p
}

// buttonChanges presses and releases the buttons from in.buttons to pressed.
func (in *wlInjector) buttonChanges(pressed server.Buttons) {
	changed := pressed ^ in.buttons
	for i, button := range evdevButtons {
		b := server.Buttons(1) << i
		if changed&b == 0 {
			continue
		}
		state := uint32(0)
		if pressed&b != 0 {
			state = 1
		}
		in.conn.Request(in.pointer, vpButton, in.time(), button, state)
	}
	in.buttons = pressed
}

// PointerDelta moves the pointer by dx, dy pixels as a mouse does, in the
// output's logical units, so the compositor passes the motion to clients
// that lock the pointer, then presses and releases the buttons that changed.
func (in *wlInjector) PointerDelta(dx, dy int, pressed server.Buttons) {
	in.mu.Lock()
	scale := 1
	if in.output != nil && in.output.scale > 0 {
		scale = in.output.scale
	}
	in.mu.Unlock()
	if dx != 0 || dy != 0 {
		in.conn.Request(in.pointer, vpMotion, in.time(),
			wayland.Fixed(float64(dx)/float64(scale)), wayland.Fixed(float64(dy)/float64(scale)))
	}
	in.buttonChanges(pressed)
	in.conn.Request(in.pointer, vpFrame)
}

// ReleaseAll releases the buttons and then the keys still held, newest
// first, which the compositor would otherwise keep down, as the virtual
// devices outlive the session.
func (in *wlInjector) ReleaseAll() {
	if in.buttons != 0 {
		in.buttonChanges(0)
		in.conn.Request(in.pointer, vpFrame)
	}
	for _, usage := range in.keys.release() {
		in.Key(usage, false)
	}
}

// Wheel scrolls by 120ths of a notch, as discrete notches once they add up
// to one. Wayland scrolls down for a positive vertical value, so a positive
// dy, up, is negated.
func (in *wlInjector) Wheel(dx, dy int) {
	if dx == 0 && dy == 0 {
		return
	}
	in.conn.Request(in.pointer, vpAxisSource, uint32(sourceWheel))
	t := in.time()
	in.axis(t, axisVertical, -dy, &in.wheelY)
	in.axis(t, axisHorizontal, dx, &in.wheelX)
	in.conn.Request(in.pointer, vpFrame)
}

// axis sends v, in 120ths of a notch, on axis, with the notches it
// completes in acc.
func (in *wlInjector) axis(t, axis uint32, v int, acc *int) {
	if v == 0 {
		return
	}
	*acc += v
	notches := *acc / 120
	*acc -= notches * 120
	value := wayland.Fixed(float64(v) * notchDistance / 120)
	if notches != 0 {
		in.conn.Request(in.pointer, vpAxisDiscrete, t, axis, value, int32(notches))
	} else {
		in.conn.Request(in.pointer, vpAxis, t, axis, value)
	}
}
