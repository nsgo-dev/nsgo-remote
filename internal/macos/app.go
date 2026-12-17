//go:build darwin

package macos

import (
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// rtldNoLoad opens a library only if the process already loaded it.
const rtldNoLoad = 0x10

// EventLoopRunning reports whether the process runs AppKit's event loop, as
// an NSGo app does: only through it does CoreGraphics hear of displays
// added after it first listed modes, such as virtual ones.
func EventLoopRunning() bool {
	appkit, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL|rtldNoLoad)
	if err != nil || appkit == 0 {
		return false
	}
	sym, err := purego.Dlsym(appkit, "NSApp")
	if err != nil || sym == 0 {
		return false
	}
	app := **(**objc.ID)(unsafe.Pointer(&sym))
	return app != 0 && objc.Send[bool](app, objc.RegisterName("isRunning"))
}

// RunEventLoop runs AppKit's event loop as an app without a Dock icon, for
// tests that need it; it must be called on the main thread, and never
// returns.
func RunEventLoop() {
	if _, err := Open("AppKit"); err != nil {
		panic(err)
	}
	app := objc.ID(objc.GetClass("NSApplication")).Send(objc.RegisterName("sharedApplication"))
	app.Send(objc.RegisterName("setActivationPolicy:"), 1) // accessory
	app.Send(objc.RegisterName("run"))
}
