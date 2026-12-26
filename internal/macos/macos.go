//go:build darwin

// Package macos reaches the CoreFoundation and CoreGraphics functions the
// macOS backends share through purego.
package macos

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Point and Rect are CGPoint and CGRect, in global display points.
type (
	Point struct{ X, Y float64 }
	Rect  struct {
		Origin Point
		Size   struct{ Width, Height float64 }
	}
)

// CoreFoundation and CoreGraphics functions, bound by Load.
var (
	CFRelease              func(ref uintptr)
	CFArrayGetCount        func(array uintptr) int
	CFArrayGetValueAtIndex func(array uintptr, i int) uintptr
	CFDictionaryCreate     func(alloc uintptr, keys, values *uintptr, n int, keyCallbacks, valueCallbacks uintptr) uintptr
	CFDictionaryGetValue   func(dict, key uintptr) uintptr
	CFGetTypeID            func(cf uintptr) uintptr
	CFBooleanGetTypeID     func() uintptr
	CFBooleanGetValue      func(b uintptr) bool
	CFNumberGetTypeID      func() uintptr
	CFStringGetLength      func(s uintptr) int
	CFStringGetCString     func(s uintptr, buf *byte, size int, encoding uint32) bool
	CFNumberGetValue       func(n uintptr, kind int, value unsafe.Pointer) bool
	CFPreferencesCopyApp   func(key, app uintptr) uintptr
	CFStringCreateWithC    func(alloc uintptr, s *byte, encoding uint32) uintptr

	CGMainDisplayID                func() uint32
	CGDisplayBounds                func(display uint32) Rect
	CGDisplayCopyDisplayMode       func(display uint32) uintptr
	CGDisplayModeGetPixelWidth     func(mode uintptr) uintptr
	CGDisplayModeGetPixelHeight    func(mode uintptr) uintptr
	CGSessionCopyCurrentDictionary func() uintptr

	ioPMAssertionDeclareUserActivity func(assertionName uintptr, userType uint32, assertionID *uint32) int32
)

// CoreFoundation constants, read by Load.
var (
	KCFBooleanTrue          uintptr
	KCFTypeDictKeyCallbacks uintptr
	KCFTypeDictValCallbacks uintptr
	KCFPreferencesAnyApp    uintptr
)

// InjectedEvent marks the events the server posts, in their EventUserData
// field, apart from those of whoever is at the computer.
const (
	EventUserData = 42 // kCGEventSourceUserData
	InjectedEvent = 0x4e5347_4f52454d
)

const (
	utf8                = 0x08000100 // kCFStringEncodingUTF8
	ioPMUserActiveLocal = 0          // kIOPMUserActiveLocal
)

var (
	// CoreGraphics is the CoreGraphics framework, for the backends' own
	// functions.
	CoreGraphics uintptr
	once         sync.Once
	loadErr      error

	wakeMu          sync.Mutex
	wakeAssertionID uint32
)

// Load opens the frameworks and binds the shared functions once.
func Load() error {
	once.Do(func() { loadErr = load() })
	return loadErr
}

func load() error {
	cf, err := Open("CoreFoundation")
	if err != nil {
		return err
	}
	if CoreGraphics, err = Open("CoreGraphics"); err != nil {
		return err
	}
	err = Bind(cf, map[string]any{
		"CFRelease":                 &CFRelease,
		"CFArrayGetCount":           &CFArrayGetCount,
		"CFArrayGetValueAtIndex":    &CFArrayGetValueAtIndex,
		"CFDictionaryCreate":        &CFDictionaryCreate,
		"CFDictionaryGetValue":      &CFDictionaryGetValue,
		"CFGetTypeID":               &CFGetTypeID,
		"CFBooleanGetTypeID":        &CFBooleanGetTypeID,
		"CFBooleanGetValue":         &CFBooleanGetValue,
		"CFNumberGetTypeID":         &CFNumberGetTypeID,
		"CFStringGetLength":         &CFStringGetLength,
		"CFStringGetCString":        &CFStringGetCString,
		"CFNumberGetValue":          &CFNumberGetValue,
		"CFPreferencesCopyAppValue": &CFPreferencesCopyApp,
		"CFStringCreateWithCString": &CFStringCreateWithC,
	}, map[string]*uintptr{
		"kCFBooleanTrue":                   &KCFBooleanTrue,
		"kCFPreferencesAnyApplication":     &KCFPreferencesAnyApp,
		"&kCFTypeDictionaryKeyCallBacks":   &KCFTypeDictKeyCallbacks,
		"&kCFTypeDictionaryValueCallBacks": &KCFTypeDictValCallbacks,
	})
	if err != nil {
		return err
	}
	if err = Bind(CoreGraphics, map[string]any{
		"CGMainDisplayID":                &CGMainDisplayID,
		"CGDisplayBounds":                &CGDisplayBounds,
		"CGDisplayCopyDisplayMode":       &CGDisplayCopyDisplayMode,
		"CGDisplayModeGetPixelWidth":     &CGDisplayModeGetPixelWidth,
		"CGDisplayModeGetPixelHeight":    &CGDisplayModeGetPixelHeight,
		"CGSessionCopyCurrentDictionary": &CGSessionCopyCurrentDictionary,
	}, nil); err != nil {
		return err
	}
	iokit, err := Open("IOKit")
	if err != nil {
		return err
	}
	return Bind(iokit, map[string]any{
		"IOPMAssertionDeclareUserActivity": &ioPMAssertionDeclareUserActivity,
	}, nil)
}

// Open opens the system framework name.
func Open(name string) (uintptr, error) {
	path := "/System/Library/Frameworks/" + name + ".framework/" + name
	lib, err := purego.Dlopen(path, purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return 0, fmt.Errorf("macos: opening %s: %w", name, err)
	}
	return lib, nil
}

// Bind binds lib's functions to the function variables in funcs and reads
// the constants in consts, by symbol; a symbol starting with & is read as its
// address rather than its value. A missing symbol fails before any is bound.
func Bind(lib uintptr, funcs map[string]any, consts map[string]*uintptr) error {
	syms := map[string]uintptr{}
	for name := range funcs {
		sym, err := purego.Dlsym(lib, name)
		if err != nil {
			return fmt.Errorf("macos: %s: %w", name, err)
		}
		syms[name] = sym
	}
	for name := range consts {
		sym, err := purego.Dlsym(lib, trimAmp(name))
		if err != nil {
			return fmt.Errorf("macos: %s: %w", trimAmp(name), err)
		}
		syms[name] = sym
	}
	for name, fn := range funcs {
		purego.RegisterFunc(fn, syms[name])
	}
	for name, v := range consts {
		if name[0] == '&' {
			*v = syms[name]
		} else {
			sym := syms[name]
			*v = **(**uintptr)(unsafe.Pointer(&sym))
		}
	}
	return nil
}

func trimAmp(name string) string {
	if name[0] == '&' {
		return name[1:]
	}
	return name
}

// GoString returns the CFString s as a Go string.
func GoString(s uintptr) string {
	if s == 0 {
		return ""
	}
	// Four bytes a UTF-16 unit bounds its UTF-8, and one more ends it.
	buf := make([]byte, 4*CFStringGetLength(s)+1)
	if !CFStringGetCString(s, &buf[0], len(buf), utf8) {
		return ""
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

// CFString returns a new CFString of s, which the caller releases.
func CFString(s string) uintptr {
	b := append([]byte(s), 0)
	return CFStringCreateWithC(0, &b[0], utf8)
}

// Preference returns the number at the user's global preference key, or
// fallback without one.
func Preference(key string, fallback float64) float64 {
	k := CFString(key)
	defer CFRelease(k)
	n := CFPreferencesCopyApp(k, KCFPreferencesAnyApp)
	if n == 0 {
		return fallback
	}
	defer CFRelease(n)
	var v float64
	if !CFNumberGetValue(n, 13, unsafe.Pointer(&v)) { // kCFNumberDoubleType
		return fallback
	}
	return v
}

// PixelSize returns display's size in physical pixels, the picture's size,
// or zero without a mode.
func PixelSize(display uint32) (width, height int) {
	m := CGDisplayCopyDisplayMode(display)
	if m == 0 {
		return 0, 0
	}
	defer CFRelease(m)
	return int(CGDisplayModeGetPixelWidth(m)), int(CGDisplayModeGetPixelHeight(m))
}

// WakeDisplay declares local user activity via IOKit so a sleeping (unlocked)
// display wakes promptly.
func WakeDisplay() error {
	if err := Load(); err != nil {
		return err
	}
	name := CFString("NSGo Remote capture")
	if name == 0 {
		return errors.New("macos: CFStringCreateWithCString returned nil")
	}
	defer CFRelease(name)

	wakeMu.Lock()
	defer wakeMu.Unlock()
	if ret := ioPMAssertionDeclareUserActivity(name, ioPMUserActiveLocal, &wakeAssertionID); ret != 0 {
		return fmt.Errorf("macos: IOPMAssertionDeclareUserActivity failed (0x%08x)", uint32(ret))
	}
	return nil
}

// ScreenLocked reports whether the current macOS GUI session is locked, off
// console, or has no active Aqua session (such as at the Login Window after
// reboot or when launched over SSH).
func ScreenLocked() bool {
	if err := Load(); err != nil {
		return true
	}
	dict := CGSessionCopyCurrentDictionary()
	if dict == 0 {
		return true
	}
	defer CFRelease(dict)
	return screenLockedFromDict(true, func(key string) (bool, bool) {
		return dictBool(dict, key)
	})
}

func screenLockedFromDict(hasDict bool, lookup func(key string) (bool, bool)) bool {
	if !hasDict {
		return true
	}
	if locked, ok := lookup("CGSSessionScreenIsLocked"); ok && locked {
		return true
	}
	if onConsole, ok := lookup("kCGSSessionOnConsoleKey"); ok && !onConsole {
		return true
	}
	if done, ok := lookup("kCGSessionLoginDoneKey"); ok && !done {
		return true
	}
	if done, ok := lookup("kCGSessionLoginDone"); ok && !done {
		return true
	}
	return false
}

func dictBool(dict uintptr, key string) (bool, bool) {
	k := CFString(key)
	if k == 0 {
		return false, false
	}
	defer CFRelease(k)
	v := CFDictionaryGetValue(dict, k)
	if v == 0 {
		return false, false
	}
	switch CFGetTypeID(v) {
	case CFBooleanGetTypeID():
		return CFBooleanGetValue(v), true
	case CFNumberGetTypeID():
		var n int32
		if CFNumberGetValue(v, 3, unsafe.Pointer(&n)) { // kCFNumberSInt32Type
			return n != 0, true
		}
	}
	return false, false
}
