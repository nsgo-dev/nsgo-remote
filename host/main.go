package host

// RunMain runs fn and returns once it has, giving the main thread to the
// system meanwhile where its backends need that: macOS shows a privacy screen
// and adds virtual displays only in a process that runs AppKit's event loop.
// An NSGo app does so already. Another program calls it from its main function,
// with runtime.LockOSThread called in an init function; fn then runs on another
// thread, and a privacy screen that cannot be taken away, since the main thread
// is stuck, ends the program with status 1.
func RunMain(fn func()) { runMainThread(fn) }
