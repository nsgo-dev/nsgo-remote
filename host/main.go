package host

// RunMain runs fn and returns once it has, giving the main thread to the
// system meanwhile where its backends need that: macOS shows a privacy screen
// and adds virtual displays only in a process that runs AppKit's event loop.
// An NSGo app does so already. Another program calls it from its main function,
// with runtime.LockOSThread called in an init function; fn then runs on another
// thread.
func RunMain(fn func()) { runMainThread(fn) }
