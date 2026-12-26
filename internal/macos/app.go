//go:build darwin

package macos

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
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
	for loopStarting.Load() && !eventLoopRunning() {
		time.Sleep(time.Millisecond)
	}
	return eventLoopRunning()
}

// loopStarting is whether StartEventLoop was told of a loop that has yet to
// run.
var loopStarting atomic.Bool

// StartEventLoop says that the main thread is about to call RunEventLoop,
// which takes a while, so EventLoopRunning waits for it.
func StartEventLoop() { loopStarting.Store(true) }

func eventLoopRunning() bool {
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

// RunEventLoop runs AppKit's event loop as an app without a Dock icon, until
// StopEventLoop; it must be called on the main thread.
func RunEventLoop() {
	if _, err := Open("AppKit"); err != nil {
		panic(err)
	}
	nameHelper()
	app := objc.ID(objc.GetClass("NSApplication")).Send(objc.RegisterName("sharedApplication"))
	app.Send(objc.RegisterName("setActivationPolicy:"), 1) // accessory
	defer loopStarting.Store(false)
	app.Send(objc.RegisterName("run"))
}

// nameHelper gives a helper program inside an app's bundle an identifier of
// its own, before AppKit tells the system about it: macOS would take it for
// another copy of the app otherwise, which opening the app may then bring up.
func nameHelper() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	str := func(s string) objc.ID {
		return objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), s)
	}
	info := objc.ID(objc.GetClass("NSBundle")).Send(objc.RegisterName("mainBundle")).Send(objc.RegisterName("infoDictionary"))
	value := func(key string) string {
		return GoString(uintptr(info.Send(objc.RegisterName("objectForKey:"), str(key))))
	}
	main, id, name := value("CFBundleExecutable"), value("CFBundleIdentifier"), filepath.Base(exe)
	if main == "" || id == "" || main == name || !objc.Send[bool](info, objc.RegisterName("isKindOfClass:"), objc.GetClass("NSMutableDictionary")) {
		return
	}
	set := objc.RegisterName("setObject:forKey:")
	info.Send(set, str(id+"."+name), str("CFBundleIdentifier"))
	info.Send(set, str(name), str("CFBundleName"))
}

// HasDesktop reports whether the process belongs to a user's desktop session,
// which AppKit needs to start.
func HasDesktop() bool {
	if Load() != nil {
		return false
	}
	dict := CGSessionCopyCurrentDictionary()
	if dict == 0 {
		return false
	}
	CFRelease(dict)
	return true
}

// StayAwake keeps macOS from slowing the process down as an app without a
// window in sight, until end.
func StayAwake() (end func()) {
	const latencyCritical, allowingSleep = 0xFF00000000, 0x00EFFFFF // NSActivityOptions
	info := objc.ID(objc.GetClass("NSProcessInfo")).Send(objc.RegisterName("processInfo"))
	reason := objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), "Remote desktop")
	activity := info.Send(objc.RegisterName("beginActivityWithOptions:reason:"), uint64(latencyCritical|allowingSleep), reason)
	activity.Send(objc.RegisterName("retain"))
	return func() {
		info.Send(objc.RegisterName("endActivity:"), activity)
		activity.Send(objc.RegisterName("release"))
	}
}

// ExitNow ends the process without the handlers that a system library may have
// left for its end, which could wait for a main thread that is stuck. The
// window server takes its windows away.
func ExitNow(code int32) {
	var exit func(int32)
	if sym, err := purego.Dlsym(purego.RTLD_DEFAULT, "_exit"); err == nil {
		purego.RegisterFunc(&exit, sym)
		exit(code)
	}
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
}

// StopEventLoop has RunEventLoop return.
func StopEventLoop() {
	_ = OnMain(func() {
		app := objc.ID(objc.GetClass("NSApplication")).Send(objc.RegisterName("sharedApplication"))
		app.Send(objc.RegisterName("stop:"), 0)
		// The loop looks whether to stop only after an event.
		const applicationDefined = 15 // NSEventTypeApplicationDefined
		ev := objc.Send[objc.ID](objc.ID(objc.GetClass("NSEvent")),
			objc.RegisterName("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:"),
			uint(applicationDefined), Point{}, uint(0), float64(0), int(0), objc.ID(0), int16(0), int(0), int(0))
		app.Send(objc.RegisterName("postEvent:atStart:"), ev, true)
	})
}

var mainQueue struct {
	once  sync.Once
	err   error
	async func(queue, context, work uintptr)
	queue uintptr
	work  uintptr

	mu   sync.Mutex
	next uintptr
	fns  map[uintptr]func()
}

// OnMain runs fn on the main thread, in the event loop that must run there,
// and returns once it has.
func OnMain(fn func()) error {
	m := &mainQueue
	m.once.Do(func() {
		sys, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			m.err = err
			return
		}
		m.fns = map[uintptr]func(){}
		m.err = Bind(sys, map[string]any{"dispatch_async_f": &m.async}, map[string]*uintptr{"&_dispatch_main_q": &m.queue})
		m.work = purego.NewCallback(func(id uintptr) {
			m.mu.Lock()
			fn := m.fns[id]
			delete(m.fns, id)
			m.mu.Unlock()
			fn()
		})
	})
	if m.err != nil {
		return m.err
	}
	done := make(chan struct{})
	m.mu.Lock()
	m.next++
	id := m.next
	m.fns[id] = func() { defer close(done); fn() }
	m.mu.Unlock()
	m.async(m.queue, id, m.work)
	<-done
	return nil
}
