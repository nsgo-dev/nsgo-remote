package display

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

// CoreGraphics' CGVirtualDisplay classes are private: without them, macOS
// follows views with the displays' own modes.
var (
	virtualOnce sync.Once
	virtualErr  error

	cgBeginDisplayConfiguration       func(config *uintptr) int32
	cgConfigureDisplayMirrorOfDisplay func(config uintptr, display, master uint32) int32
	cgCompleteDisplayConfiguration    func(config uintptr, option uint32) int32
	cgCancelDisplayConfiguration      func(config uintptr) int32
	cgRestorePermanentConfiguration   func()
	dispatchQueueCreate               func(label *byte, attr uintptr) uintptr

	selAlloc, selInit, selRelease                       objc.SEL
	selSetQueue, selSetName, selSetMaxPixelsWide        objc.SEL
	selSetMaxPixelsHigh, selSetSizeInMillimeters        objc.SEL
	selSetVendorID, selSetProductID, selSetSerialNum    objc.SEL
	selInitWithDescriptor, selApplySettings, selDisplay objc.SEL
	selSetHiDPI, selSetModes, selInitMode               objc.SEL
	selArrayWithObject, selStringWithUTF8               objc.SEL
	virtualQueue                                        uintptr
)

// configureForAppOnly is kCGConfigureForAppOnly: a configuration that
// lasts until the process exits, however it does.
const configureForAppOnly = 0

func loadVirtual() error {
	if !macos.EventLoopRunning() {
		return errors.New("display: virtual displays need AppKit's event loop, which this process does not run")
	}
	virtualOnce.Do(func() {
		if virtualErr = load(); virtualErr != nil {
			return
		}
		for _, c := range []string{"CGVirtualDisplay", "CGVirtualDisplayDescriptor", "CGVirtualDisplaySettings", "CGVirtualDisplayMode"} {
			if objc.GetClass(c) == 0 {
				virtualErr = fmt.Errorf("display: this macOS has no %s", c)
				return
			}
		}
		if virtualErr = macos.Bind(macos.CoreGraphics, map[string]any{
			"CGBeginDisplayConfiguration":            &cgBeginDisplayConfiguration,
			"CGConfigureDisplayMirrorOfDisplay":      &cgConfigureDisplayMirrorOfDisplay,
			"CGCompleteDisplayConfiguration":         &cgCompleteDisplayConfiguration,
			"CGCancelDisplayConfiguration":           &cgCancelDisplayConfiguration,
			"CGRestorePermanentDisplayConfiguration": &cgRestorePermanentConfiguration,
		}, nil); virtualErr != nil {
			return
		}
		sys, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			virtualErr = fmt.Errorf("display: opening libSystem: %w", err)
			return
		}
		if virtualErr = macos.Bind(sys, map[string]any{"dispatch_queue_create": &dispatchQueueCreate}, nil); virtualErr != nil {
			return
		}
		label := []byte("NSGo Remote virtual display\x00")
		virtualQueue = dispatchQueueCreate(&label[0], 0)
		for sel, name := range map[*objc.SEL]string{
			&selAlloc: "alloc", &selInit: "init", &selRelease: "release",
			&selSetQueue: "setQueue:", &selSetName: "setName:",
			&selSetMaxPixelsWide: "setMaxPixelsWide:", &selSetMaxPixelsHigh: "setMaxPixelsHigh:",
			&selSetSizeInMillimeters: "setSizeInMillimeters:",
			&selSetVendorID:          "setVendorID:", &selSetProductID: "setProductID:", &selSetSerialNum: "setSerialNum:",
			&selInitWithDescriptor: "initWithDescriptor:", &selApplySettings: "applySettings:",
			&selDisplay: "displayID", &selSetHiDPI: "setHiDPI:", &selSetModes: "setModes:",
			&selInitMode:        "initWithWidth:height:refreshRate:",
			&selArrayWithObject: "arrayWithObject:", &selStringWithUTF8: "stringWithUTF8String:",
		} {
			*sel = objc.RegisterName(name)
		}
	})
	return virtualErr
}

// size is CGSize.
type size struct{ Width, Height float64 }

const (
	// virtualRefresh is the virtual display's refresh rate in hertz.
	virtualRefresh = 60
	// virtualWait bounds how long macOS may take to add, set or remove the
	// virtual display.
	virtualWait = 5 * time.Second
)

// macVirtual is a CGVirtualDisplay of this process, which macOS removes as
// the process exits, however it does.
type macVirtual struct {
	obj      objc.ID
	id       uint32
	physical uint32 // the display that mirrors it
}

var (
	virtualMu sync.Mutex
	virtuals  = map[string]*macVirtual{}
)

// Fits reports whether display name has a mode of exactly the view's
// pixels that Follow would set.
func (macDisplays) Fits(name string, width, height int, scale float64) (bool, error) {
	id, ok := onlineID(name)
	if !ok {
		return false, fmt.Errorf("display: no display %s", name)
	}
	cur := macos.CGDisplayCopyDisplayMode(id)
	if cur == 0 {
		return false, errors.New("display: the display has no mode")
	}
	current := modeOf(cur)
	macos.CFRelease(cur)
	refs := usableModes(id)
	defer refs.release()
	return Fits(refs.modes, current, width, height, scale), nil
}

// AddVirtual adds a CGVirtualDisplay of the view's pixels and makes display
// name mirror it, so the desktop draws on the virtual display at the view's
// size, with the menu bar where name had it, and name shows it scaled.
func (macDisplays) AddVirtual(name string, width, height int, scale float64) (string, error) {
	if err := loadVirtual(); err != nil {
		return "", err
	}
	physical, ok := DisplayID(name)
	if !ok {
		return "", fmt.Errorf("display: no display %s", name)
	}
	v, err := newVirtual(width, height, scale)
	if err != nil {
		return "", err
	}
	v.physical = physical
	if err := v.apply(width, height, scale); err != nil {
		v.remove()
		return "", err
	}
	vid := uuid(v.id)
	virtualMu.Lock()
	virtuals[vid] = v
	virtualMu.Unlock()
	return vid, nil
}

func newVirtual(width, height int, scale float64) (*macVirtual, error) {
	desc := objc.ID(objc.GetClass("CGVirtualDisplayDescriptor")).Send(selAlloc).Send(selInit)
	defer desc.Send(selRelease)
	desc.Send(selSetQueue, virtualQueue)
	desc.Send(selSetName, objc.ID(objc.GetClass("NSString")).Send(selStringWithUTF8, "NSGo Remote\x00"))
	// The most pixels any mode may have, which macOS fixes as it makes the
	// display: an 8K view's.
	desc.Send(selSetMaxPixelsWide, uint32(7680))
	desc.Send(selSetMaxPixelsHigh, uint32(4320))
	// About 110 points an inch, as a desktop display has.
	mm := 25.4 / 110 / orOne(scale)
	objc.Send[struct{}](desc, selSetSizeInMillimeters, size{float64(width) * mm, float64(height) * mm})
	// One product, so macOS keeps the one display's arrangement; removing it
	// waits until it is gone, as a twin would not come online.
	desc.Send(selSetVendorID, uint32(0x4e53))
	desc.Send(selSetProductID, uint32(0x4752))
	desc.Send(selSetSerialNum, uint32(1))
	obj := objc.ID(objc.GetClass("CGVirtualDisplay")).Send(selAlloc).Send(selInitWithDescriptor, desc)
	if obj == 0 {
		return nil, errors.New("display: macOS refused to make a virtual display")
	}
	v := &macVirtual{obj: obj, id: objc.Send[uint32](obj, selDisplay)}
	if v.id == 0 {
		v.remove()
		return nil, errors.New("display: the virtual display has no ID")
	}
	return v, nil
}

// SetVirtual sets virtual display vid's mode to the view's pixels.
func (macDisplays) SetVirtual(vid string, width, height int, scale float64) error {
	virtualMu.Lock()
	v := virtuals[vid]
	virtualMu.Unlock()
	if v == nil {
		return fmt.Errorf("display: %s is no virtual display of this process", vid)
	}
	return v.apply(width, height, scale)
}

// apply gives the virtual display a mode of the view's pixels, HiDPI at
// half as many points for a scale of 1.5 or more with even sides, sets it,
// since macOS adds modes of its own and sets one of those, and has the
// physical display mirror it, which new settings undo. A HiDPI mode too
// small for the desktop leaves the pixels at a scale of 1.
func (v *macVirtual) apply(width, height int, scale float64) error {
	hiDPI := scale >= 1.5 && width%2 == 0 && height%2 == 0
	w, h, want := width, height, 1.0
	if hiDPI {
		w, h, want = width/2, height/2, 2
	}
	mode := objc.ID(objc.GetClass("CGVirtualDisplayMode")).Send(selAlloc)
	mode = objc.Send[objc.ID](mode, selInitMode, uint32(w), uint32(h), float64(virtualRefresh))
	defer mode.Send(selRelease)
	settings := objc.ID(objc.GetClass("CGVirtualDisplaySettings")).Send(selAlloc).Send(selInit)
	defer settings.Send(selRelease)
	settings.Send(selSetHiDPI, uint32(boolInt(hiDPI)))
	settings.Send(selSetModes, objc.ID(objc.GetClass("NSArray")).Send(selArrayWithObject, mode))
	if !objc.Send[bool](v.obj, selApplySettings, settings) {
		return fmt.Errorf("display: macOS refused a %dx%d virtual display", width, height)
	}
	var err error
	if waitFor(func() bool {
		refs := usableModes(v.id)
		defer refs.release()
		best := -1
		for i, m := range refs.modes {
			if m.Width == width && m.Height == height && (best < 0 || math.Abs(m.Scale-want) < 0.01) {
				best = i
			}
		}
		if best >= 0 {
			// Setting a mode lasts until the process exits, which holds the
			// display until remove restores the configuration.
			err = set(v.id, refs.refs[best])
		}
		return best >= 0
	}) != nil {
		return fmt.Errorf("display: the virtual display offers no %dx%d mode", width, height)
	}
	if err != nil {
		return err
	}
	if err := mirror(v.physical, v.id); err != nil {
		return err
	}
	// The mirror set takes a moment; until then, List shows both.
	if waitFor(func() bool { return !isActive(v.physical) }) != nil {
		return errors.New("display: the display did not mirror the virtual one")
	}
	return nil
}

// RemoveVirtual removes virtual display vid, which ends the mirror set it
// leads. With no such display of this process, there is nothing to remove:
// macOS removed it with the process that made it.
func (macDisplays) RemoveVirtual(name, vid string) error {
	virtualMu.Lock()
	v := virtuals[vid]
	delete(virtuals, vid)
	virtualMu.Unlock()
	if v == nil {
		return nil
	}
	return v.remove()
}

// remove restores the displays' configuration, which drops what holds the
// virtual display, as its mode and mirror set do, releases it and waits
// until it is gone and the display that mirrored it is back.
func (v *macVirtual) remove() error {
	cgRestorePermanentConfiguration()
	v.obj.Send(selRelease)
	if err := waitFor(func() bool { return !isOnline(v.id) && (v.physical == 0 || isActive(v.physical)) }); err != nil {
		return errors.New("display: macOS kept the virtual display")
	}
	return nil
}

// mirror makes display mirror master until the process exits.
func mirror(display, master uint32) error {
	var config uintptr
	if e := cgBeginDisplayConfiguration(&config); e != 0 {
		return fmt.Errorf("display: CGBeginDisplayConfiguration failed with CGError %d", e)
	}
	if e := cgConfigureDisplayMirrorOfDisplay(config, display, master); e != 0 {
		cgCancelDisplayConfiguration(config)
		return fmt.Errorf("display: CGConfigureDisplayMirrorOfDisplay failed with CGError %d", e)
	}
	if e := cgCompleteDisplayConfiguration(config, configureForAppOnly); e != 0 {
		return fmt.Errorf("display: CGCompleteDisplayConfiguration failed with CGError %d", e)
	}
	return nil
}

// waitFor polls done until it reports true or virtualWait passes.
func waitFor(done func() bool) error {
	deadline := time.Now().Add(virtualWait)
	for !done() {
		if time.Now().After(deadline) {
			return errors.New("display: timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

func isActive(id uint32) bool {
	ids, err := active()
	return err == nil && slices.Contains(ids, id)
}

func isOnline(id uint32) bool {
	ids, err := online()
	return err == nil && slices.Contains(ids, id)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
