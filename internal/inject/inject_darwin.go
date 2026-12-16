package inject

import (
	"errors"
	"math"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/oneo-me/nsgo-remote/internal/macos"
	"github.com/oneo-me/nsgo-remote/internal/rfb"
	"github.com/oneo-me/nsgo-remote/server"
)

// ErrPermission reports a server without the Accessibility permission,
// without which macOS drops the events it posts.
var ErrPermission = errors.New("inject: macOS drops the input until NSGo Remote, or the terminal running it, " +
	"is allowed in System Settings > Privacy & Security > Accessibility; allow it and start it again")

var (
	cgPreflightPostEventAccess                     func() bool
	cgRequestPostEventAccess                       func() bool
	cgEventSourceCreate                            func(state int32) uintptr
	cgEventSourceSetLocalEventsSuppressionInterval func(source uintptr, seconds float64)
	cgEventCreateKeyboardEvent                     func(source uintptr, key uint16, down bool) uintptr
	cgEventKeyboardSetUnicode                      func(event uintptr, n uint, s *uint16)
	cgEventCreateMouseEvent                        func(source uintptr, kind uint32, at macos.Point, button uint32) uintptr
	cgEventCreateScrollWheel                       func(source uintptr, units, count uint32, wheel1, wheel2, wheel3 int32) uintptr
	cgEventGetFlags                                func(event uintptr) uint64
	cgEventSetFlags                                func(event uintptr, flags uint64)
	cgEventSetIntegerValueField                    func(event uintptr, field uint32, value int64)
	cgEventPost                                    func(tap uint32, event uintptr)
	cgAssociateMouseAndMouseCursorPosition         func(connected bool) int32
	cgWarpMouseCursorPosition                      func(at macos.Point) int32

	loadOnce sync.Once
	loadErr  error
)

func load() error {
	loadOnce.Do(func() {
		if loadErr = macos.Load(); loadErr != nil {
			return
		}
		loadErr = macos.Bind(macos.CoreGraphics, map[string]any{
			"CGPreflightPostEventAccess":                     &cgPreflightPostEventAccess,
			"CGRequestPostEventAccess":                       &cgRequestPostEventAccess,
			"CGEventSourceCreate":                            &cgEventSourceCreate,
			"CGEventSourceSetLocalEventsSuppressionInterval": &cgEventSourceSetLocalEventsSuppressionInterval,
			"CGEventCreateKeyboardEvent":                     &cgEventCreateKeyboardEvent,
			"CGEventKeyboardSetUnicodeString":                &cgEventKeyboardSetUnicode,
			"CGEventCreateMouseEvent":                        &cgEventCreateMouseEvent,
			"CGEventCreateScrollWheelEvent2":                 &cgEventCreateScrollWheel,
			"CGEventGetFlags":                                &cgEventGetFlags,
			"CGEventSetFlags":                                &cgEventSetFlags,
			"CGEventSetIntegerValueField":                    &cgEventSetIntegerValueField,
			"CGEventPost":                                    &cgEventPost,
			"CGAssociateMouseAndMouseCursorPosition":         &cgAssociateMouseAndMouseCursorPosition,
			"CGWarpMouseCursorPosition":                      &cgWarpMouseCursorPosition,
		}, nil)
	})
	return loadErr
}

// CGEventType, CGEventField and CGEventFlags values of CGEventTypes.h.
const (
	leftDown, leftUp, rightDown, rightUp  = 1, 2, 3, 4
	mouseMoved, leftDragged, rightDragged = 5, 6, 7
	otherDown, otherUp, otherDragged      = 25, 26, 27

	fieldClickState   = 1
	fieldButtonNumber = 3
	fieldDeltaX       = 4 // kCGMouseEventDeltaX
	fieldDeltaY       = 5 // kCGMouseEventDeltaY

	flagShift, flagControl, flagOption, flagCommand   = 0x20000, 0x40000, 0x80000, 0x100000
	flagNumericPad, flagSecondaryFn, flagNonCoalesced = 0x200000, 0x800000, 0x100

	hidSystemState = 1 // kCGEventSourceStateHIDSystemState
	hidTap         = 0 // kCGHIDEventTap
	unitPixel      = 0 // kCGScrollEventUnitPixel
)

// sideFlags are IOKit's device-dependent flags of each modifier, in the
// order of Modifiers' bits, which tell left keys from right ones.
var sideFlags = [8]uint64{0x1, 0x2, 0x20, 0x8, 0x2000, 0x4, 0x40, 0x10}

// buttons are the pointer's buttons in CGMouseButton's order.
var buttons = [...]server.Buttons{server.ButtonLeft, server.ButtonRight, server.ButtonMiddle, server.ButtonBack, server.ButtonForward}

// notchPoints is how far a wheel notch scrolls, as three lines do.
const notchPoints = 40

// macInjector posts CGEvents to the HID system. The session calls it from
// one goroutine, in order.
type macInjector struct {
	source  uintptr
	mods    Modifiers
	buttons server.Buttons
	at      macos.Point
	hasAt   bool
	clicks  clicks
	// wheel keeps the wheel's fractions of a point, in 120ths.
	wheelX, wheelY int
	bridge         *rfb.Bridge
	nativeReady    bool

	// Hooks for unit tests; nil uses CoreGraphics / Accessibility APIs.
	checkPermissionFn func() bool
	initNativeFn      func()
}

// New returns the injector into this session, asking for the Accessibility
// permission when the server lacks it.
func New() (server.Injector, error) {
	return NewWithBridge(nil)
}

// NewWithBridge returns the macOS injector paired with a shared loopback RFB
// bridge used while the screen is locked. When the screen is already locked
// (or at the Login Window), the Accessibility TCC check and CGEvent source
// initialization are deferred until the first unlocked native injection.
func NewWithBridge(bridge *rfb.Bridge) (server.Injector, error) {
	if err := load(); err != nil {
		return nil, err
	}
	return newInjectorWithBridge(bridge, nil, nil)
}

func newInjectorWithBridge(bridge *rfb.Bridge, checkPerm func() bool, initNative func()) (*macInjector, error) {
	in := &macInjector{
		bridge:            bridge,
		checkPermissionFn: checkPerm,
		initNativeFn:      initNative,
	}
	if bridge == nil || !bridge.IsLocked() {
		if !in.ensureNative() {
			return nil, ErrPermission
		}
	}
	return in, nil
}

func (in *macInjector) ensureNative() bool {
	if in.nativeReady {
		return true
	}
	var ok bool
	if in.checkPermissionFn != nil {
		ok = in.checkPermissionFn()
	} else {
		ok = cgPreflightPostEventAccess() || cgRequestPostEventAccess()
	}
	if !ok {
		return false
	}
	if in.initNativeFn != nil {
		in.initNativeFn()
	} else {
		interval := macos.Preference("com.apple.mouse.doubleClickThreshold", 0.5)
		source := cgEventSourceCreate(hidSystemState)
		if source != 0 {
			cgEventSourceSetLocalEventsSuppressionInterval(source, 0)
		}
		in.source = source
		in.clicks = clicks{interval: time.Duration(interval * float64(time.Second))}
	}
	in.nativeReady = true
	return true
}

func (in *macInjector) lockedClient() (*rfb.Client, bool) {
	if in.bridge == nil {
		return nil, false
	}
	if cli := in.bridge.Client(); cli != nil {
		return cli, true
	}
	return nil, in.bridge.IsLocked()
}

func (in *macInjector) flags() uint64 {
	f := uint64(flagNonCoalesced)
	for i, side := range sideFlags {
		if in.mods&(1<<i) != 0 {
			f |= side
		}
	}
	if in.mods.Shift() {
		f |= flagShift
	}
	if in.mods.Ctrl() {
		f |= flagControl
	}
	if in.mods.Alt() {
		f |= flagOption
	}
	if in.mods.GUI() {
		f |= flagCommand
	}
	return f
}

func (in *macInjector) post(event uintptr) {
	if event == 0 {
		return
	}
	cgEventPost(hidTap, event)
	macos.CFRelease(event)
}

// Key posts the key with the modifiers the client holds, keeping the flags
// macOS gives arrow and function keys.
func (in *macInjector) Key(usage Usage, down bool) {
	if cli, locked := in.lockedClient(); locked {
		if cli != nil {
			cli.Key(usage, down)
		}
		return
	}
	if !in.ensureNative() {
		return
	}
	in.mods.Update(usage, down)
	code, ok := macKeys[usage]
	if !ok {
		return
	}
	ev := cgEventCreateKeyboardEvent(in.source, code, down)
	if ev == 0 {
		return
	}
	cgEventSetFlags(ev, cgEventGetFlags(ev)&(flagNumericPad|flagSecondaryFn)|in.flags())
	in.post(ev)
}

// maxUnicode is the most UTF-16 units macOS takes in one key event.
const maxUnicode = 20

// Text posts text as key events of no key carrying its characters, without
// modifiers so a held shortcut key never turns them into commands.
func (in *macInjector) Text(text string) {
	if cli, locked := in.lockedClient(); locked {
		if cli != nil {
			cli.Text(text)
		}
		return
	}
	if !in.ensureNative() {
		return
	}
	units := utf16.Encode([]rune(text))
	for len(units) > 0 {
		n := min(len(units), maxUnicode)
		if n < len(units) && utf16.IsSurrogate(rune(units[n-1])) && units[n-1] < 0xDC00 {
			n-- // keep a surrogate pair in one event
		}
		for _, down := range []bool{true, false} {
			ev := cgEventCreateKeyboardEvent(in.source, 0, down)
			if ev == 0 {
				continue
			}
			cgEventKeyboardSetUnicode(ev, uint(n), &units[0])
			cgEventSetFlags(ev, flagNonCoalesced)
			in.post(ev)
		}
		units = units[n:]
	}
}

// Pointer moves the pointer to a pixel of the main display, the picture,
// and presses and releases the buttons that changed there.
func (in *macInjector) Pointer(x, y int, pressed server.Buttons) {
	if cli, locked := in.lockedClient(); locked {
		if cli != nil {
			cli.Pointer(x, y, pressed)
		}
		return
	}
	if !in.ensureNative() {
		return
	}
	next := point(x, y)
	dx, dy := pointerDelta(in.at, next, in.hasAt)
	moved := !in.hasAt || next != in.at
	in.at, in.hasAt = next, true
	changed := pressed ^ in.buttons
	if changed == 0 {
		in.warp()
		in.move(dx, dy)
		return
	}
	if moved {
		in.warp()
	}
	for i, b := range buttons {
		if changed&b == 0 {
			continue
		}
		down := pressed&b != 0
		var kind uint32
		switch {
		case i == 0 && down:
			kind = leftDown
		case i == 0:
			kind = leftUp
		case i == 1 && down:
			kind = rightDown
		case i == 1:
			kind = rightUp
		case down:
			kind = otherDown
		default:
			kind = otherUp
		}
		ev := cgEventCreateMouseEvent(in.source, kind, in.at, uint32(i))
		if ev == 0 {
			continue
		}
		cgEventSetIntegerValueField(ev, fieldButtonNumber, int64(i))
		cgEventSetIntegerValueField(ev, fieldClickState, int64(in.clicks.count(i, down, in.at, time.Now())))
		cgEventSetFlags(ev, in.flags())
		in.post(ev)
		in.buttons ^= b
	}
}

func (in *macInjector) warp() {
	cgAssociateMouseAndMouseCursorPosition(true)
	cgWarpMouseCursorPosition(in.at)
}

func pointerDelta(prev, next macos.Point, hasPrev bool) (dx, dy int64) {
	if !hasPrev {
		return 0, 0
	}
	return int64(math.Round(next.X - prev.X)), int64(math.Round(next.Y - prev.Y))
}

// move posts a move, or a drag of the first button held.
func (in *macInjector) move(dx, dy int64) {
	kind, button := uint32(mouseMoved), 0
	for i, b := range buttons {
		if in.buttons&b != 0 {
			kind, button = otherDragged, i
			switch i {
			case 0:
				kind = leftDragged
			case 1:
				kind = rightDragged
			}
			break
		}
	}
	ev := cgEventCreateMouseEvent(in.source, kind, in.at, uint32(button))
	if ev == 0 {
		return
	}
	cgEventSetIntegerValueField(ev, fieldDeltaX, dx)
	cgEventSetIntegerValueField(ev, fieldDeltaY, dy)
	if kind != mouseMoved {
		cgEventSetIntegerValueField(ev, fieldButtonNumber, int64(button))
	}
	cgEventSetFlags(ev, in.flags())
	in.post(ev)
}

// point returns the global point of the main display's pixel at x, y,
// clamped to the display.
func point(x, y int) macos.Point {
	id := macos.CGMainDisplayID()
	b := macos.CGDisplayBounds(id)
	w, h := macos.PixelSize(id)
	if w <= 0 || h <= 0 {
		return b.Origin
	}
	x, y = max(0, min(x, w-1)), max(0, min(y, h-1))
	return macos.Point{
		X: b.Origin.X + float64(x)*b.Size.Width/float64(w),
		Y: b.Origin.Y + float64(y)*b.Size.Height/float64(h),
	}
}

// Wheel scrolls by points, keeping the fractions for the next turn. A
// positive dy scrolls up, a wheel turned away from the user, and a positive
// dx right, which macOS's wheel 2 takes as negative.
func (in *macInjector) Wheel(dx, dy int) {
	if cli, locked := in.lockedClient(); locked {
		if cli != nil {
			cli.Wheel(dx, dy)
		}
		return
	}
	if !in.ensureNative() {
		return
	}
	in.wheelX += dx * notchPoints
	in.wheelY += dy * notchPoints
	px, py := in.wheelX/120, in.wheelY/120
	in.wheelX -= px * 120
	in.wheelY -= py * 120
	if px == 0 && py == 0 {
		return
	}
	ev := cgEventCreateScrollWheel(in.source, unitPixel, 2, int32(py), int32(-px), 0)
	if ev == 0 {
		return
	}
	cgEventSetFlags(ev, in.flags())
	in.post(ev)
}

// clickDistance is how far, in points, a press may be from the last to
// count as its double click.
const clickDistance = 4

// clicks counts the presses of a button, as macOS counts double and
// triple clicks: a press soon after one of the same button and near it adds
// one, any other starts at one.
type clicks struct {
	interval time.Duration
	button   int
	at       macos.Point
	time     time.Time
	n        int
}

// count returns the click count of the press or release of button at at,
// now. A release keeps its press's count.
func (c *clicks) count(button int, down bool, at macos.Point, now time.Time) int {
	if !down {
		if button == c.button {
			return c.n
		}
		return 1
	}
	if c.n > 0 && button == c.button && now.Sub(c.time) <= c.interval &&
		math.Hypot(at.X-c.at.X, at.Y-c.at.Y) <= clickDistance {
		c.n++
	} else {
		c.n = 1
	}
	c.button, c.at, c.time = button, at, now
	return c.n
}
