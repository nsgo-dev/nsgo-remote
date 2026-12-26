//go:build darwin && !ios

package cover

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

var shared = &Cover{desk: &mac{}, text: English}

// Shared returns the cover of this Mac's displays, for a process that runs
// AppKit's event loop. It is one for the whole process, as is what its
// captures leave out.
func Shared() *Cover { return shared }

const (
	// coverLevel is NSScreenSaverWindowLevel, above the menu bar and the Dock
	// and below the lock screen.
	coverLevel = 1000

	// The mark is a checkerboard of two near-blacks, markInset points from the
	// display's bottom right.
	markCells = 4
	markCell  = 4 // points
	markSide  = markCells * markCell
	markInset = 32
	// markTint is how far a cell's color stands out at least, of 16, and
	// markDark how bright it is at most.
	markTint = 5
	markDark = 40

	// callWait bounds each of ScreenCaptureKit's answers.
	callWait = 5 * time.Second

	keyEscape    = 53
	eventKeyDown = 10
	eventKeyUp   = 11
	// The events that tell a tap it was turned off.
	tapTimedOut, tapUserInput = 0xFFFFFFFE, 0xFFFFFFFF
	fieldKeycode              = 9
	hidSystemState            = 1
)

// markColors are the mark's two colors in red, green and blue.
var markColors = [2][3]byte{{16, 0, 16}, {0, 16, 0}}

func markColor(x, y int) [3]byte { return markColors[(x+y)%2] }

// marked reports whether tight BGRA rows of side × side pixels show the mark:
// by the middle of each cell, and by which channel is brighter there, since
// scaling blurs the edges and a display's colors shift the values.
func marked(bgra []byte, side int) bool {
	cell := side / markCells
	if cell < 2 || len(bgra) < side*side*4 {
		return false
	}
	for cy := range markCells {
		for cx := range markCells {
			var red, green, blue, n int
			for y := cy*cell + cell/4; y < (cy+1)*cell-cell/4; y++ {
				for x := cx*cell + cell/4; x < (cx+1)*cell-cell/4; x++ {
					p := bgra[(y*side+x)*4:]
					blue, green, red, n = blue+int(p[0]), green+int(p[1]), red+int(p[2]), n+1
				}
			}
			red, green, blue = red/n, green/n, blue/n
			tint := min(red, blue) - green
			if markColor(cx, cy) == markColors[1] {
				tint = green - max(red, blue)
			}
			if tint < markTint || max(red, green, blue) > markDark {
				return false
			}
		}
	}
	return true
}

var (
	cgEventTapCreate              func(tap, place, options uint32, mask uint64, callback, info uintptr) uintptr
	cgEventTapEnable              func(tap uintptr, on bool)
	cgEventTapIsEnabled           func(tap uintptr) bool
	cgEventGetIntegerValueField   func(event uintptr, field uint32) int64
	cgEventSourceKeyState         func(state int32, key uint16) bool
	cgPreflightListenEventAccess  func() bool
	cgPreflightPostEventAccess    func() bool
	cfMachPortCreateRunLoopSource func(alloc, port uintptr, order int) uintptr
	cfMachPortInvalidate          func(port uintptr)
	cfRunLoopGetCurrent           func() uintptr
	cfRunLoopRunInMode            func(mode uintptr, seconds float64, returnAfterSource bool) int32
	cfRunLoopStop                 func(loop uintptr)
	cfRunLoopAddSource            func(loop, source, mode uintptr)
	cfRunLoopRemoveSource         func(loop, source, mode uintptr)
	isSecureEventInputEnabled     func() bool
	runLoopDefaultMode            uintptr
	tapCallback                   uintptr

	loadOnce sync.Once
	loadErr  error
)

func load() error {
	loadOnce.Do(func() {
		if loadErr = macos.Load(); loadErr != nil {
			return
		}
		if loadErr = macos.Bind(macos.CoreGraphics, map[string]any{
			"CGEventTapCreate":             &cgEventTapCreate,
			"CGEventTapEnable":             &cgEventTapEnable,
			"CGEventTapIsEnabled":          &cgEventTapIsEnabled,
			"CGEventGetIntegerValueField":  &cgEventGetIntegerValueField,
			"CGEventSourceKeyState":        &cgEventSourceKeyState,
			"CGPreflightListenEventAccess": &cgPreflightListenEventAccess,
			"CGPreflightPostEventAccess":   &cgPreflightPostEventAccess,
		}, nil); loadErr != nil {
			return
		}
		cf, err := macos.Open("CoreFoundation")
		if err != nil {
			loadErr = err
			return
		}
		if loadErr = macos.Bind(cf, map[string]any{
			"CFMachPortCreateRunLoopSource": &cfMachPortCreateRunLoopSource,
			"CFMachPortInvalidate":          &cfMachPortInvalidate,
			"CFRunLoopGetCurrent":           &cfRunLoopGetCurrent,
			"CFRunLoopRunInMode":            &cfRunLoopRunInMode,
			"CFRunLoopStop":                 &cfRunLoopStop,
			"CFRunLoopAddSource":            &cfRunLoopAddSource,
			"CFRunLoopRemoveSource":         &cfRunLoopRemoveSource,
		}, map[string]*uintptr{"kCFRunLoopDefaultMode": &runLoopDefaultMode}); loadErr != nil {
			return
		}
		carbon, err := macos.Open("Carbon")
		if err != nil {
			loadErr = err
			return
		}
		if loadErr = macos.Bind(carbon, map[string]any{
			"IsSecureEventInputEnabled": &isSecureEventInputEnabled,
		}, nil); loadErr != nil {
			return
		}
		tapCallback = purego.NewCallback(onKey)
	})
	return loadErr
}

// mac is this Mac's desk.
type mac struct {
	// area, when set, is where on the main display the cover goes instead of
	// over all of it, for the test that must leave the displays alone.
	area *screen
}

func (m *mac) ready() error {
	if !macos.EventLoopRunning() {
		return errors.New("cover: a cover needs AppKit's event loop, which this process does not run")
	}
	return load()
}

func (*mac) locked() bool { return macos.ScreenLocked() }

func (m *mac) screens() []screen {
	if m.area != nil {
		return []screen{*m.area}
	}
	var out []screen
	_ = macos.OnMain(func() {
		list := class("NSScreen").Send(sel("screens"))
		for i := range objc.Send[uint](list, sel("count")) {
			s := list.Send(sel("objectAtIndex:"), i)
			num := s.Send(sel("deviceDescription")).Send(sel("objectForKey:"), nsString("NSScreenNumber"))
			f := objc.Send[macos.Rect](s, sel("frame"))
			out = append(out, screen{
				id: objc.Send[uint32](num, sel("unsignedIntValue")),
				x:  f.Origin.X, y: f.Origin.Y, width: f.Size.Width, height: f.Size.Height,
			})
		}
	})
	return out
}

func (*mac) exclude(ctx context.Context, panels []panel) error {
	ids := make([]uint32, 0, len(panels))
	for _, p := range panels {
		ids = append(ids, p.(*macPanel).id)
	}
	ctx, cancel := context.WithTimeout(ctx, callWait)
	defer cancel()
	return capture.Exclude(ctx, ids)
}

// macPanel is an NSPanel over one display.
type macPanel struct {
	window objc.ID
	id     uint32 // its CGWindowID
	screen screen
}

func (*mac) open(s screen) (panel, error) {
	p := &macPanel{screen: s}
	err := macos.OnMain(func() {
		const (
			nonactivating   = 1 << 7 // NSWindowStyleMaskNonactivatingPanel, borderless otherwise
			buffered        = 2      // NSBackingStoreBuffered
			animationNone   = 2      // NSWindowAnimationBehaviorNone
			allSpaces       = 1 << 0
			stationary      = 1 << 4
			ignoresCycle    = 1 << 6
			fullScreenAux   = 1 << 8
			everySpaceAlone = allSpaces | stationary | ignoresCycle | fullScreenAux
		)
		frame := rect(s.x, s.y, s.width, s.height)
		w := class("NSPanel").Send(sel("alloc")).Send(sel("initWithContentRect:styleMask:backing:defer:"),
			frame, uint(nonactivating), uint(buffered), false)
		if w == 0 {
			return
		}
		w.Send(sel("setReleasedWhenClosed:"), false)
		w.Send(sel("setLevel:"), coverLevel)
		w.Send(sel("setCollectionBehavior:"), uint(everySpaceAlone))
		w.Send(sel("setIgnoresMouseEvents:"), true) // the client's clicks reach what is beneath
		w.Send(sel("setHidesOnDeactivate:"), false)
		w.Send(sel("setBecomesKeyOnlyIfNeeded:"), true)
		w.Send(sel("setCanHide:"), false)
		w.Send(sel("setHasShadow:"), false)
		w.Send(sel("setAnimationBehavior:"), animationNone)
		w.Send(sel("setOpaque:"), false)
		w.Send(sel("setBackgroundColor:"), class("NSColor").Send(sel("clearColor")))
		w.Send(sel("setFrame:display:"), frame, false) // not kept below the menu bar
		content := w.Send(sel("contentView"))
		for cy := range markCells {
			for cx := range markCells {
				c := markColor(cx, cy)
				// AppKit's y runs up.
				v := class("NSView").Send(sel("alloc")).Send(sel("initWithFrame:"), rect(
					s.width-markInset+float64(cx*markCell), markInset-float64((cy+1)*markCell), markCell, markCell))
				v.Send(sel("setWantsLayer:"), true)
				v.Send(sel("layer")).Send(sel("setBackgroundColor:"), color(c[0], c[1], c[2]).Send(sel("CGColor")))
				content.Send(sel("addSubview:"), v)
				v.Send(sel("release"))
			}
		}
		w.Send(sel("orderFrontRegardless"))
		p.window, p.id = w, uint32(max(objc.Send[int](w, sel("windowNumber")), 0))
	})
	if err != nil {
		return nil, err
	}
	if p.id == 0 {
		p.close()
		return nil, errors.New("cover: macOS made no window for the cover")
	}
	return p, nil
}

func (p *macPanel) seen(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, callWait)
	defer cancel()
	x, y := p.markAt()
	bgra, side, err := capture.Patch(ctx, p.screen.id, x, y, markSide)
	if err != nil {
		return false, fmt.Errorf("cover: looking at a capture of the display: %w", err)
	}
	return marked(bgra, side), nil
}

// markAt is the mark's place in points from its display's top left. A cover of
// the whole display has its bottom right at the display's.
func (p *macPanel) markAt() (x, y float64) {
	bounds := macos.CGDisplayBounds(p.screen.id)
	main := macos.CGDisplayBounds(macos.CGMainDisplayID())
	// AppKit counts from the main display's bottom, CoreGraphics from its top.
	bottom := main.Size.Height - p.screen.y
	return p.screen.x + p.screen.width - markInset - bounds.Origin.X, bottom - markInset - bounds.Origin.Y
}

func (p *macPanel) darken(t Text) {
	_ = macos.OnMain(func() {
		if p.window == 0 {
			return
		}
		content := p.window.Send(sel("contentView"))
		content.Send(sel("setSubviews:"), class("NSArray").Send(sel("array")))
		p.window.Send(sel("setBackgroundColor:"), class("NSColor").Send(sel("blackColor")))
		p.window.Send(sel("setOpaque:"), true)
		for _, l := range []struct {
			text    string
			size    float64
			gray    byte
			above   bool
			spacing float64
		}{{t.Line, 15, 0x6c, true, 3}, {t.Hint, 13, 0x54, false, 5}} {
			f := class("NSTextField").Send(sel("labelWithString:"), nsString(l.text))
			f.Send(sel("setFont:"), class("NSFont").Send(sel("systemFontOfSize:"), l.size))
			f.Send(sel("setTextColor:"), color(l.gray, l.gray, l.gray))
			f.Send(sel("sizeToFit"))
			r := objc.Send[macos.Rect](f, sel("frame"))
			y := p.screen.height/2 + l.spacing
			if !l.above {
				y = p.screen.height/2 - l.spacing - r.Size.Height
			}
			f.Send(sel("setFrameOrigin:"), macos.Point{X: float64(int((p.screen.width - r.Size.Width) / 2)), Y: float64(int(y))})
			content.Send(sel("addSubview:"), f)
		}
		p.window.Send(sel("orderFrontRegardless"))
	})
}

func (p *macPanel) raise() {
	_ = macos.OnMain(func() {
		if p.window != 0 {
			p.window.Send(sel("orderFrontRegardless"))
		}
	})
}

func (p *macPanel) close() {
	_ = macos.OnMain(func() {
		if p.window == 0 {
			return
		}
		p.window.Send(sel("orderOut:"), 0)
		p.window.Send(sel("close"))
		p.window.Send(sel("release"))
		p.window = 0
	})
}

// The tap that watches the keyboard, of the one cover up at a time, and
// whether it saw Escape go down at the computer and not up again.
var (
	tapPort    atomic.Uintptr
	escapeDown atomic.Bool
)

func onKey(_ uintptr, kind uintptr, event uintptr, _ uintptr) uintptr {
	switch uint32(kind) {
	case tapTimedOut, tapUserInput:
		if t := tapPort.Load(); t != 0 {
			cgEventTapEnable(t, true)
		}
	case eventKeyDown, eventKeyUp:
		if cgEventGetIntegerValueField(event, fieldKeycode) == keyEscape &&
			cgEventGetIntegerValueField(event, macos.EventUserData) != macos.InjectedEvent {
			escapeDown.Store(kind == eventKeyDown)
		}
	}
	return event
}

// watch taps the keyboard where the process may listen to it, as one that may
// inject input can, and never asks: a cover brings up no dialog. The tap has a
// thread of its own, so that the key works while the main one is stuck.
func (*mac) watch() (stop func(), err error) {
	if !cgPreflightPostEventAccess() && !cgPreflightListenEventAccess() {
		return nil, errNoKey
	}
	escapeDown.Store(false)
	var stopping atomic.Bool
	started, ended := make(chan uintptr), make(chan struct{})
	go func() {
		defer close(ended)
		runtime.LockOSThread() // and ends with the goroutine
		const sessionTap, headInsert, listenOnly = 1, 0, 1
		port := cgEventTapCreate(sessionTap, headInsert, listenOnly, 1<<eventKeyDown|1<<eventKeyUp, tapCallback, 0)
		if port == 0 {
			started <- 0
			return
		}
		defer macos.CFRelease(port)
		defer cfMachPortInvalidate(port)
		source := cfMachPortCreateRunLoopSource(0, port, 0)
		if source == 0 {
			started <- 0
			return
		}
		defer macos.CFRelease(source)
		loop := cfRunLoopGetCurrent()
		cfRunLoopAddSource(loop, source, runLoopDefaultMode)
		defer cfRunLoopRemoveSource(loop, source, runLoopDefaultMode)
		tapPort.Store(port)
		defer tapPort.Store(0)
		cgEventTapEnable(port, true)
		started <- loop
		for !stopping.Load() {
			// A stop from before it runs is lost, hence the second.
			cfRunLoopRunInMode(runLoopDefaultMode, 1, false)
		}
	}()
	loop := <-started
	if loop == 0 {
		return nil, errNoKey
	}
	return func() {
		stopping.Store(true)
		cfRunLoopStop(loop)
		<-ended
	}, nil
}

var errNoKey = errors.New("cover: macOS does not let this process see the key that lifts the cover")

func (*mac) held() bool {
	// A password field keeps keys from taps. The key's own state counts the
	// client's Escape too.
	if isSecureEventInputEnabled() {
		return cgEventSourceKeyState(hidSystemState, keyEscape)
	}
	return escapeDown.Load()
}

func sel(name string) objc.SEL  { return objc.RegisterName(name) }
func class(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

func nsString(s string) objc.ID {
	return class("NSString").Send(sel("stringWithUTF8String:"), s)
}

func color(r, g, b byte) objc.ID {
	return class("NSColor").Send(sel("colorWithSRGBRed:green:blue:alpha:"),
		float64(r)/255, float64(g)/255, float64(b)/255, 1.0)
}

func rect(x, y, width, height float64) macos.Rect {
	r := macos.Rect{Origin: macos.Point{X: x, Y: y}}
	r.Size.Width, r.Size.Height = width, height
	return r
}
