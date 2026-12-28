package display

import (
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

var (
	cgGetActiveDisplayList      func(max uint32, displays *uint32, count *uint32) int32
	cgGetOnlineDisplayList      func(max uint32, displays *uint32, count *uint32) int32
	cgDisplayCopyAllModes       func(display uint32, options uintptr) uintptr
	cgDisplaySetDisplayMode     func(display uint32, mode, options uintptr) int32
	cgDisplayModeGetWidth       func(mode uintptr) uintptr
	cgDisplayModeGetRefreshRate func(mode uintptr) float64
	cgDisplayModeUsableForGUI   func(mode uintptr) bool
	cgDisplayCreateUUID         func(display uint32) uintptr
	cfUUIDCreateString          func(alloc, uuid uintptr) uintptr
	cfDictionaryGetCount        func(dict uintptr) int
	cfDictionaryGetTypeID       func() uintptr
	cfDictionaryGetKeysValues   func(dict uintptr, keys, values *uintptr)
	cgDisplayIsBuiltin          func(display uint32) bool
	// displayInfo is CoreDisplay's CoreDisplay_DisplayCreateInfoDictionary,
	// the source of displays' names on Apple silicon; nil where missing.
	displayInfo func(display uint32) uintptr

	// allModes asks for every mode, the HiDPI ones included, which macOS
	// otherwise lists only at their low resolution.
	allModes uintptr

	loadOnce sync.Once
	loadErr  error
)

func load() error {
	loadOnce.Do(func() {
		if loadErr = macos.Load(); loadErr != nil {
			return
		}
		var showDuplicates uintptr
		loadErr = macos.Bind(macos.CoreGraphics, map[string]any{
			"CGGetActiveDisplayList":             &cgGetActiveDisplayList,
			"CGGetOnlineDisplayList":             &cgGetOnlineDisplayList,
			"CGDisplayCopyAllDisplayModes":       &cgDisplayCopyAllModes,
			"CGDisplaySetDisplayMode":            &cgDisplaySetDisplayMode,
			"CGDisplayModeGetWidth":              &cgDisplayModeGetWidth,
			"CGDisplayModeGetRefreshRate":        &cgDisplayModeGetRefreshRate,
			"CGDisplayModeIsUsableForDesktopGUI": &cgDisplayModeUsableForGUI,
			"CGDisplayIsBuiltin":                 &cgDisplayIsBuiltin,
		}, map[string]*uintptr{
			"kCGDisplayShowDuplicateLowResolutionModes": &showDuplicates,
		})
		if loadErr != nil {
			return
		}
		cf, err := macos.Open("CoreFoundation")
		if err != nil {
			loadErr = err
			return
		}
		cs, err := macos.Open("ColorSync")
		if err != nil {
			loadErr = err
			return
		}
		if loadErr = macos.Bind(cf, map[string]any{
			"CFUUIDCreateString":           &cfUUIDCreateString,
			"CFDictionaryGetCount":         &cfDictionaryGetCount,
			"CFDictionaryGetTypeID":        &cfDictionaryGetTypeID,
			"CFDictionaryGetKeysAndValues": &cfDictionaryGetKeysValues,
		}, nil); loadErr != nil {
			return
		}
		if cd, err := macos.Open("CoreDisplay"); err == nil {
			// A name is a nicety: without CoreDisplay, displays go by number.
			macos.Bind(cd, map[string]any{"CoreDisplay_DisplayCreateInfoDictionary": &displayInfo}, nil)
		}
		if loadErr = macos.Bind(cs, map[string]any{"CGDisplayCreateUUIDFromDisplayID": &cgDisplayCreateUUID}, nil); loadErr != nil {
			return
		}
		keys, values := []uintptr{showDuplicates}, []uintptr{macos.KCFBooleanTrue}
		allModes = macos.CFDictionaryCreate(0, &keys[0], &values[0], 1, macos.KCFTypeDictKeyCallbacks, macos.KCFTypeDictValCallbacks)
	})
	return loadErr
}

// macDisplays sets modes through CGDisplaySetDisplayMode. Displays are named
// by their UUIDs, which outlive a display's ID across reconnections.
type macDisplays struct{}

// New returns the backend of this system's displays.
func New() (Backend, error) {
	if err := load(); err != nil {
		return nil, err
	}
	return macDisplays{}, nil
}

func (macDisplays) Modes() (map[string]Mode, error) {
	ids, err := active()
	if err != nil {
		return nil, err
	}
	modes := map[string]Mode{}
	for _, id := range ids {
		m := macos.CGDisplayCopyDisplayMode(id)
		if m == 0 {
			continue
		}
		modes[uuid(id)] = modeOf(m)
		macos.CFRelease(m)
	}
	return modes, nil
}

// List returns the active displays, the main one first, with their bounds
// in global points.
func List() ([]Info, error) {
	if err := load(); err != nil {
		return nil, err
	}
	ids, err := active()
	if err != nil {
		return nil, err
	}
	main := macos.CGMainDisplayID()
	var list []Info
	for n, id := range ids {
		m := macos.CGDisplayCopyDisplayMode(id)
		if m == 0 {
			continue
		}
		mode := modeOf(m)
		macos.CFRelease(m)
		b := macos.CGDisplayBounds(id)
		d := Info{
			ID: uuid(id), Name: name(id, n), Primary: id == main,
			Bounds: Rect{b.Origin.X, b.Origin.Y, b.Size.Width, b.Size.Height},
			Width:  mode.Width, Height: mode.Height, Scale: mode.Scale,
		}
		if d.Primary {
			list = append([]Info{d}, list...)
		} else {
			list = append(list, d)
		}
	}
	return list, nil
}

// DisplayID returns the CGDirectDisplayID of the active display uuid names,
// the main display's for "".
func DisplayID(uuidName string) (uint32, bool) {
	if load() != nil {
		return 0, false
	}
	if uuidName == "" {
		return macos.CGMainDisplayID(), true
	}
	ids, err := active()
	if err != nil {
		return 0, false
	}
	for _, id := range ids {
		if uuid(id) == uuidName {
			return id, true
		}
	}
	return 0, false
}

// name returns the display's product name, as System Settings shows it, or
// one by its place in the list.
func name(id uint32, n int) string {
	if displayInfo != nil {
		if info := displayInfo(id); info != 0 {
			defer macos.CFRelease(info)
			key := macos.CFString("DisplayProductName")
			names := macos.CFDictionaryGetValue(info, key)
			macos.CFRelease(key)
			// The names by locale: any will do, as most displays have one.
			if names != 0 && macos.CFGetTypeID(names) == cfDictionaryGetTypeID() && cfDictionaryGetCount(names) > 0 {
				count := cfDictionaryGetCount(names)
				keys, values := make([]uintptr, count), make([]uintptr, count)
				cfDictionaryGetKeysValues(names, &keys[0], &values[0])
				if s := macos.GoString(values[0]); s != "" {
					return s
				}
			}
		}
	}
	if cgDisplayIsBuiltin(id) {
		return "Built-in Display"
	}
	return fmt.Sprintf("Display %d", n+1)
}

// Follow sets display name's mode, the main display's for "".
func (macDisplays) Follow(name string, width, height int, scale float64) error {
	id, ok := DisplayID(name)
	if !ok {
		return fmt.Errorf("display: no display %s", name)
	}
	cur := macos.CGDisplayCopyDisplayMode(id)
	if cur == 0 {
		return errors.New("display: the display has no mode")
	}
	current := modeOf(cur)
	macos.CFRelease(cur)
	refs := usableModes(id)
	defer refs.release()
	i := Closest(refs.modes, current, width, height, scale)
	if i < 0 || refs.modes[i] == current {
		return nil
	}
	return set(id, refs.refs[i])
}

func (macDisplays) Fixed(name string) bool {
	id, ok := DisplayID(name)
	if !ok {
		return false
	}
	refs := usableModes(id)
	defer refs.release()
	return sameSize(refs.modes)
}

func (macDisplays) Set(name string, mode Mode) error {
	ids, err := active()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if uuid(id) != name {
			continue
		}
		refs := usableModes(id)
		defer refs.release()
		for i, m := range refs.modes {
			if m.Width == mode.Width && m.Height == mode.Height &&
				math.Abs(m.Scale-mode.Scale) < 0.01 && math.Abs(m.Refresh-mode.Refresh) < 0.5 {
				return set(id, refs.refs[i])
			}
		}
		return fmt.Errorf("display: %s has no mode %+v", name, mode)
	}
	return fmt.Errorf("display: no display %s", name)
}

func set(id uint32, mode uintptr) error {
	if e := cgDisplaySetDisplayMode(id, mode, 0); e != 0 {
		return fmt.Errorf("display: CGDisplaySetDisplayMode failed with CGError %d", e)
	}
	return nil
}

func active() ([]uint32, error) {
	ids := make([]uint32, 32)
	var n uint32
	if e := cgGetActiveDisplayList(uint32(len(ids)), &ids[0], &n); e != 0 {
		return nil, fmt.Errorf("display: CGGetActiveDisplayList failed with CGError %d", e)
	}
	return ids[:n], nil
}

// online returns the displays connected, those mirroring another included,
// which active leaves out.
func online() ([]uint32, error) {
	ids := make([]uint32, 32)
	var n uint32
	if e := cgGetOnlineDisplayList(uint32(len(ids)), &ids[0], &n); e != 0 {
		return nil, fmt.Errorf("display: CGGetOnlineDisplayList failed with CGError %d", e)
	}
	return ids[:n], nil
}

// onlineID returns the CGDirectDisplayID of the connected display uuid
// names, as DisplayID does, also while it mirrors another.
func onlineID(uuidName string) (uint32, bool) {
	if id, ok := DisplayID(uuidName); ok {
		return id, true
	}
	ids, err := online()
	if err != nil {
		return 0, false
	}
	for _, id := range ids {
		if uuid(id) == uuidName {
			return id, true
		}
	}
	return 0, false
}

// modeRefs are a display's modes and the CGDisplayModes they come from,
// which live as long as the array holding them.
type modeRefs struct {
	list  uintptr
	modes []Mode
	refs  []uintptr
}

func (r modeRefs) release() {
	if r.list != 0 {
		macos.CFRelease(r.list)
	}
}

// usableModes returns display id's modes usable for the desktop, which the
// caller releases.
func usableModes(id uint32) modeRefs {
	r := modeRefs{list: cgDisplayCopyAllModes(id, allModes)}
	if r.list == 0 {
		return r
	}
	list := r.list
	for i := range macos.CFArrayGetCount(list) {
		m := macos.CFArrayGetValueAtIndex(list, i)
		if cgDisplayModeUsableForGUI(m) {
			r.modes = append(r.modes, modeOf(m))
			r.refs = append(r.refs, m)
		}
	}
	return r
}

func modeOf(m uintptr) Mode {
	w, pw := cgDisplayModeGetWidth(m), macos.CGDisplayModeGetPixelWidth(m)
	scale := 1.0
	if w > 0 {
		scale = math.Round(float64(pw)/float64(w)*100) / 100
	}
	return Mode{
		Width: int(pw), Height: int(macos.CGDisplayModeGetPixelHeight(m)),
		Scale: scale, Refresh: cgDisplayModeGetRefreshRate(m),
	}
}

func uuid(id uint32) string {
	u := cgDisplayCreateUUID(id)
	if u == 0 {
		return fmt.Sprint(id)
	}
	defer macos.CFRelease(u)
	s := cfUUIDCreateString(0, u)
	if s == 0 {
		return fmt.Sprint(id)
	}
	defer macos.CFRelease(s)
	return macos.GoString(s)
}
