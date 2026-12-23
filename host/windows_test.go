//go:build windows

package host

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/cursor"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/encode"
	"github.com/nsgo-dev/nsgo-remote/internal/inject"
	"github.com/nsgo-dev/nsgo-remote/internal/windows"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// windowsTest runs the tests that drive this PC: they type into a window of
// the test's, move the pointer and change the primary display's mode.
const windowsTest = "NSGO_REMOTE_WINDOWS"

// system is the primary display's backend and its mode before the tests,
// with the journal of the servers the tests start.
type system struct {
	modes   display.Backend
	id      string
	before  display.Mode
	home    string
	journal string
}

func windowsPC(t *testing.T) *system {
	if os.Getenv(windowsTest) == "" {
		t.Skipf("set %s=1 to type, click and change display modes on this PC", windowsTest)
	}
	modes, err := display.New()
	if err != nil {
		t.Fatal(err)
	}
	// The display wakes, since a sleeping one shows no changes to capture.
	setExecState.Call(2) // ES_DISPLAY_REQUIRED
	s := &system{modes: modes, home: t.TempDir()}
	s.journal = filepath.Join(s.home, "nsgo-remote", "display-journal.json")
	s.id, s.before = s.main(t)
	t.Cleanup(func() {
		if _, m := s.main(t); m != s.before {
			t.Errorf("the tests left the display at %+v; setting %+v back", m, s.before)
			s.modes.Set(s.id, s.before)
		}
	})
	return s
}

// main returns the display's ID and mode: the one whose mode the servers
// change, or the only one.
func (s *system) main(t *testing.T) (string, display.Mode) {
	t.Helper()
	modes, err := s.modes.Modes()
	if err != nil {
		t.Fatal(err)
	}
	if s.id != "" {
		return s.id, modes[s.id]
	}
	if len(modes) != 1 {
		t.Skipf("the tests need one display, not %d", len(modes))
	}
	for id, m := range modes {
		return id, m
	}
	return "", display.Mode{}
}

func (s *system) mode(t *testing.T) display.Mode { _, m := s.main(t); return m }

// serve starts the server in a process of its own, with its journal in
// the test's home.
func (s *system) serve(t *testing.T) (*exec.Cmd, net.Conn) {
	return childEnv(t, "LOCALAPPDATA="+s.home)
}

func (s *system) connect(t *testing.T, stream net.Conn, view display.Mode) *client.Session {
	t.Helper()
	c, err := client.Connect(stream, client.Config{
		Decoders: decoders{}, Presenter: presenter{},
		Width: view.Width, Height: view.Height, Scale: view.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// follows waits until the display has view's size; Windows picks the scale.
func (s *system) follows(t *testing.T, view display.Mode) {
	t.Helper()
	waitFor(t, fmt.Sprintf("the display to follow %dx%d", view.Width, view.Height), func() bool {
		m := s.mode(t)
		return m.Width == view.Width && m.Height == view.Height
	})
}

func (s *system) restored(t *testing.T) {
	t.Helper()
	waitFor(t, "the display to be restored", func() bool { return s.mode(t) == s.before && !exists(s.journal) })
}

// The views are modes of a 2560 × 1440 monitor, neither its own.
var (
	viewFullHD = display.Mode{Width: 1920, Height: 1080, Scale: 1}
	viewHDPlus = display.Mode{Width: 1600, Height: 900, Scale: 1}
)

func TestWindowsFollowAndEnd(t *testing.T) {
	s := windowsPC(t)
	cmd, stream := s.serve(t)
	c := s.connect(t, stream, viewFullHD)
	s.follows(t, viewFullHD)
	if !exists(s.journal) {
		t.Fatal("the display changed without a journal")
	}
	c.Resize(viewHDPlus.Width, viewHDPlus.Height, viewHDPlus.Scale)
	s.follows(t, viewHDPlus)
	t.Logf("following %dx%d the display is %+v", viewHDPlus.Width, viewHDPlus.Height, s.mode(t))
	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.restored(t)
}

func TestWindowsRestoreAfterBrokenStream(t *testing.T) {
	s := windowsPC(t)
	cmd, stream := s.serve(t)
	s.connect(t, stream, viewFullHD)
	s.follows(t, viewFullHD)
	stream.Close()
	cmd.Wait()
	s.restored(t)
}

func TestWindowsRestoreAfterKill(t *testing.T) {
	s := windowsPC(t)
	cmd, stream := s.serve(t)
	s.connect(t, stream, viewFullHD)
	s.follows(t, viewFullHD)
	cmd.Process.Kill()
	cmd.Wait()
	if !exists(s.journal) {
		t.Fatal("the killed server left no journal")
	}
	t.Logf("after the kill the display is %+v", s.mode(t))
	_, stream = s.serve(t)
	s.restored(t)
	stream.Close()
}

var (
	user32             = windows.User32
	createWindowEx     = user32.NewProc("CreateWindowExW")
	destroyWindow      = user32.NewProc("DestroyWindow")
	getMessage         = user32.NewProc("GetMessageW")
	translateMessage   = user32.NewProc("TranslateMessage")
	dispatchMessage    = user32.NewProc("DispatchMessageW")
	postThreadMsg      = user32.NewProc("PostThreadMessageW")
	sendMessage        = user32.NewProc("SendMessageW")
	clientToScreen     = user32.NewProc("ClientToScreen")
	getClientRect      = user32.NewProc("GetClientRect")
	getForeground      = user32.NewProc("GetForegroundWindow")
	setForeground      = user32.NewProc("SetForegroundWindow")
	getCursorPos       = user32.NewProc("GetCursorPos")
	getDoubleClickTime = user32.NewProc("GetDoubleClickTime")
	getGUIThreadInfo   = user32.NewProc("GetGUIThreadInfo")
	getThreadID        = windows.Kernel32.NewProc("GetCurrentThreadId")
	setExecState       = windows.Kernel32.NewProc("SetThreadExecutionState")
	immAssociate       = syscall.NewLazyDLL("imm32.dll").NewProc("ImmAssociateContext")
)

// Window messages and styles of WinUser.h.
const (
	wmQuit, wmGetText, wmGetTextLength              = 0x12, 0x0D, 0x0E
	emGetSel, emGetFirstVisibleLine, emLineFromChar = 0xB0, 0xCE, 0xC9
	emLineIndex, emPosFromChar, emCharFromPos       = 0xBB, 0xD6, 0xD7
	wsOverlappedWindow, wsVisible, wsVScroll        = 0xCF0000, 0x10000000, 0x200000
	wsChild                                         = 0x40000000
	esMultiline, esAutoVScroll, esNoHideSel         = 0x4, 0x40, 0x100
	guiPopupMenuMode                                = 0x10
	windowX, windowY, windowWidth, windowHeight     = 100, 100, 900, 700
	lineCount, notches                              = 300, 10
	settle                                          = 300 * time.Millisecond
)

type point struct{ X, Y int32 }

// editor is a multiline edit control the test owns, on a thread of its own
// that pumps its messages, read through messages from the test's.
type editor struct {
	frame  uintptr
	hwnd   uintptr
	thread uintptr
	done   chan struct{}
}

func newEditor(t *testing.T) *editor {
	t.Helper()
	e := &editor{done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer close(e.done)
		e.thread, _, _ = getThreadID.Call()
		// A top-level edit control never scrolls, so it fills a window of
		// the static class, whose own procedure does nothing.
		frame, err := create("STATIC", wsOverlappedWindow|wsVisible, windowX, windowY, windowWidth, windowHeight, 0)
		if frame == 0 {
			ready <- err
			return
		}
		var r [4]int32
		getClientRect.Call(frame, uintptr(unsafe.Pointer(&r)))
		hwnd, err := create("EDIT", wsChild|wsVisible|wsVScroll|esMultiline|esAutoVScroll|esNoHideSel, 0, 0, r[2], r[3], frame)
		if hwnd == 0 {
			destroyWindow.Call(frame)
			ready <- err
			return
		}
		e.frame, e.hwnd = frame, hwnd
		// Without an input method the keys type the US layout's characters
		// whatever language the user has on.
		immAssociate.Call(hwnd, 0)
		setForeground.Call(frame)
		ready <- nil
		var msg [48]byte
		for {
			if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
				break
			}
			translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
		destroyWindow.Call(e.frame)
	}()
	if err := <-ready; err != nil {
		t.Fatalf("creating the edit window: %v", err)
	}
	t.Cleanup(func() {
		postThreadMsg.Call(e.thread, wmQuit, 0, 0)
		<-e.done
	})
	return e
}

func create(class string, style uintptr, x, y, w, h int32, parent uintptr) (uintptr, error) {
	name, _ := syscall.UTF16PtrFromString(class)
	hwnd, _, err := createWindowEx.Call(0, uintptr(unsafe.Pointer(name)), 0, style,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, 0, 0, 0)
	return hwnd, err
}

func (e *editor) send(msg, w, l uintptr) uintptr {
	r, _, _ := sendMessage.Call(e.hwnd, msg, w, l)
	return r
}

func (e *editor) text() string {
	n := e.send(wmGetTextLength, 0, 0)
	buf := make([]uint16, n+1)
	e.send(wmGetText, n+1, uintptr(unsafe.Pointer(&buf[0])))
	return syscall.UTF16ToString(buf)
}

// selection returns the selection's start and end in UTF-16 units.
func (e *editor) selection() (start, end int) {
	var s, en uint32
	e.send(emGetSel, uintptr(unsafe.Pointer(&s)), uintptr(unsafe.Pointer(&en)))
	return int(s), int(en)
}

func (e *editor) selected() string {
	s, en := e.selection()
	u := syscall.StringToUTF16(e.text())
	return syscall.UTF16ToString(u[s:en])
}

func (e *editor) line(char int) int { return int(e.send(emLineFromChar, uintptr(char), 0)) }

func (e *editor) firstVisible() int { return int(e.send(emGetFirstVisibleLine, 0, 0)) }

// at returns the screen pixel of char's top left in the control, which is
// also the picture's, the primary monitor's top left being the screen's.
func (e *editor) at(char int) point {
	r := e.send(emPosFromChar, uintptr(char), 0)
	p := point{int32(int16(r)), int32(int16(r >> 16))}
	clientToScreen.Call(e.hwnd, uintptr(unsafe.Pointer(&p)))
	return p
}

// charAt returns the character the client point of screen pixel p is on.
func (e *editor) charAt(p point) int {
	var origin point
	clientToScreen.Call(e.hwnd, uintptr(unsafe.Pointer(&origin)))
	c := point{p.X - origin.X, p.Y - origin.Y}
	return int(uint16(e.send(emCharFromPos, 0, uintptr(uint16(c.X))|uintptr(uint16(c.Y))<<16)))
}

func (e *editor) front() bool {
	fg, _, _ := getForeground.Call()
	return fg == e.frame
}

// menuOpen reports whether a context menu of the control's thread is open.
func (e *editor) menuOpen() bool {
	var info struct {
		size, flags uint32
		rest        [6]uintptr
		caret       [4]int32
	}
	info.size = uint32(unsafe.Sizeof(info))
	getGUIThreadInfo.Call(e.thread, uintptr(unsafe.Pointer(&info)))
	return info.flags&guiPopupMenuMode != 0
}

// input is a session whose view is the display's own mode, so the display
// stays as it is, with helpers to send input to the editor.
type input struct {
	t *testing.T
	c *client.Session
	e *editor
}

// front stops the test unless the editor is in front, so it never types or
// clicks into another app someone brought forward.
func (in *input) front() {
	in.t.Helper()
	if !in.e.front() {
		in.t.Fatal("the edit window lost the front; stopping before typing elsewhere")
	}
}

func (in *input) keys(usages ...inject.Usage) {
	in.front()
	for _, u := range usages {
		in.c.Key(u, true)
		in.c.Key(u, false)
	}
}

// chord presses keys in order and releases them in reverse.
func (in *input) chord(usages ...inject.Usage) {
	in.front()
	for _, u := range usages {
		in.c.Key(u, true)
	}
	for i := len(usages) - 1; i >= 0; i-- {
		in.c.Key(usages[i], false)
	}
}

func (in *input) pointer(p point, b client.Buttons) {
	in.c.Pointer(int(p.X), int(p.Y), b)
	time.Sleep(15 * time.Millisecond)
}

func (in *input) click(p point, n int, b client.Buttons) {
	for range n {
		in.pointer(p, b)
		in.pointer(p, 0)
	}
	time.Sleep(settle)
}

// typed waits until the editor holds want.
func (in *input) typed(want string) {
	in.t.Helper()
	var got string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if got = in.e.text(); got == want {
			return
		}
		if time.Now().After(deadline) {
			in.t.Fatalf("the editor holds %q, want %q", got, want)
		}
	}
}

func TestWindowsInput(t *testing.T) {
	s := windowsPC(t)
	e := newEditor(t)
	_, stream := s.serve(t)
	in := &input{t: t, c: s.connect(t, stream, s.before), e: e}
	defer in.c.Close()

	// The pointer lands on the pixel it is sent to, and a click brings the
	// window to the front however Windows took SetForegroundWindow.
	target := point{windowX + windowWidth/2, windowY + windowHeight/2}
	in.pointer(target, 0)
	var cur point
	waitFor(t, "the pointer to move", func() bool {
		getCursorPos.Call(uintptr(unsafe.Pointer(&cur)))
		return cur == target
	})
	in.click(target, 1, client.ButtonLeft)
	waitFor(t, "the edit window to come to the front", e.front)

	in.chord(inject.KeyLeftShift, inject.KeyH)
	in.keys(inject.KeyE, inject.KeyL, inject.KeyL, inject.KeyO, inject.KeySpace)
	in.c.Text("世界 🙂")
	in.keys(inject.KeyEnter)
	in.typed("Hello 世界 🙂\r\n")

	in.keys(inject.KeyBackspace)
	in.chord(inject.KeyRightShift, inject.Key1)
	in.typed("Hello 世界 🙂!")

	in.chord(inject.KeyLeftCtrl, inject.KeyHome)
	in.chord(inject.KeyLeftShift, inject.KeyEnd)
	in.chord(inject.KeyLeftCtrl, inject.KeyC)
	in.keys(inject.KeyEnd)
	in.chord(inject.KeyRightCtrl, inject.KeyV)
	in.typed("Hello 世界 🙂!Hello 世界 🙂!")

	// The edit control has no Ctrl+A, so the selection runs from the start
	// to the end.
	in.chord(inject.KeyLeftCtrl, inject.KeyHome)
	in.chord(inject.KeyLeftCtrl, inject.KeyLeftShift, inject.KeyEnd)
	in.keys(inject.KeyDelete)
	in.typed("")

	var lines strings.Builder
	for i := 1; i <= lineCount; i++ {
		fmt.Fprintf(&lines, "line %d\n", i)
	}
	in.c.Text(lines.String())
	in.typed(strings.ReplaceAll(lines.String(), "\n", "\r\n"))
	in.chord(inject.KeyLeftCtrl, inject.KeyHome)
	time.Sleep(settle)

	// A click puts the caret where it lands.
	start := int(e.send(emLineIndex, 4, 0)) // line 5
	p := e.at(start + 2)
	p.Y += 4
	in.click(p, 1, client.ButtonLeft)
	if s, en := e.selection(); s != en || s != e.charAt(p) {
		t.Errorf("a click selected %d to %d, want the caret at %d", s, en, e.charAt(p))
	}

	// Windows has no triple click: a press soon after a double click is a
	// single one again, so the double click waits out the last click.
	interval, _, _ := getDoubleClickTime.Call()
	time.Sleep(time.Duration(interval) * time.Millisecond)
	in.click(p, 2, client.ButtonLeft)
	if got := e.selected(); strings.TrimSpace(got) != "line" {
		t.Errorf("a double click selected %q, want the word line", got)
	}

	// A drag from line 5 to line 15 selects the lines between.
	end := e.at(int(e.send(emLineIndex, 14, 0)) + 3)
	end.Y += 4
	in.pointer(p, client.ButtonLeft)
	for i := int32(1); i <= 10; i++ {
		in.pointer(point{p.X + (end.X-p.X)*i/10, p.Y + (end.Y-p.Y)*i/10}, client.ButtonLeft)
	}
	in.pointer(end, 0)
	time.Sleep(settle)
	if s, en := e.selection(); e.line(s) != 4 || e.line(en) != 14 {
		t.Errorf("a drag selected lines %d to %d, want 4 to 14", e.line(s), e.line(en))
	}

	in.front()
	for range notches {
		in.c.Wheel(0, -120)
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(settle)
	down := e.firstVisible()
	if down == 0 {
		t.Error("scrolling down left the first line in view")
	}
	in.front()
	for range notches {
		in.c.Wheel(0, 120)
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(settle)
	if up := e.firstVisible(); up != 0 {
		t.Errorf("after scrolling back up line %d is the first in view, want 0", up)
	}
	t.Logf("%d notches scroll %d lines", notches, down)

	in.front()
	in.click(p, 1, client.ButtonRight)
	waitFor(t, "the context menu", e.menuOpen)
	in.c.Key(inject.KeyEscape, true)
	in.c.Key(inject.KeyEscape, false)
	waitFor(t, "the context menu to close", func() bool { return !e.menuOpen() })

	in.chord(inject.KeyRightCtrl, inject.KeyEnd)
	in.chord(inject.KeyRightCtrl, inject.KeyRightShift, inject.KeyHome)
	in.keys(inject.KeyBackspace)
	in.typed("")
}

var (
	gdi32            = syscall.NewLazyDLL("gdi32.dll")
	getDC            = user32.NewProc("GetDC")
	releaseDC        = user32.NewProc("ReleaseDC")
	fillRect         = user32.NewProc("FillRect")
	peekMessage      = user32.NewProc("PeekMessageW")
	createSolidBrush = gdi32.NewProc("CreateSolidBrush")
	deleteObject     = gdi32.NewProc("DeleteObject")
)

const (
	wsPopup                         = 0x80000000
	wsExTopmost, wsExToolWindow     = 0x8, 0x80
	wsExNoActivate, wsExTransparent = 0x8000000, 0x20
	pmRemove                        = 1
	paintInterval                   = time.Second / 120
	swatchX, swatchY, swatchSize    = 200, 200, 120
	swatchR, swatchG, swatchB       = 32, 128, 224
	tickerX, tickerY, tickerSize    = 40, 40, 64
)

// paint shows a topmost square at x, y that neither activates nor takes
// clicks, filled with color(i), as 0x00BBGGRR, 120 times a second until the
// test ends.
func paint(t *testing.T, x, y, size int, color func(i int) uint32) {
	t.Helper()
	ready := make(chan error, 1)
	done := make(chan struct{})
	quit := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer close(done)
		name, _ := syscall.UTF16PtrFromString("STATIC")
		hwnd, _, err := createWindowEx.Call(wsExTopmost|wsExToolWindow|wsExNoActivate|wsExTransparent,
			uintptr(unsafe.Pointer(name)), 0, wsPopup|wsVisible,
			uintptr(x), uintptr(y), uintptr(size), uintptr(size), 0, 0, 0, 0)
		if hwnd == 0 {
			ready <- err
			return
		}
		defer destroyWindow.Call(hwnd)
		ready <- nil
		r := [4]int32{0, 0, int32(size), int32(size)}
		var msg [48]byte
		for i := 0; ; i++ {
			for {
				if ok, _, _ := peekMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmRemove); ok == 0 {
					break
				}
				translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
				dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
			}
			brush, _, _ := createSolidBrush.Call(uintptr(color(i)))
			dc, _, _ := getDC.Call(hwnd)
			fillRect.Call(dc, uintptr(unsafe.Pointer(&r)), brush)
			releaseDC.Call(hwnd, dc)
			deleteObject.Call(brush)
			select {
			case <-quit:
				return
			case <-time.After(paintInterval):
			}
		}
	}()
	if err := <-ready; err != nil {
		t.Fatalf("creating the painted window: %v", err)
	}
	t.Cleanup(func() { close(quit); <-done })
	time.Sleep(settle)
}

var (
	initTouchInjection = user32.NewProc("InitializeTouchInjection")
	injectTouchInput   = user32.NewProc("InjectTouchInput")
	getCursorInfo      = user32.NewProc("GetCursorInfo")
)

// pointerTouchInfo is POINTER_TOUCH_INFO with the POINTER_INFO it starts with.
type pointerTouchInfo struct {
	pointerType, pointerID, frameID, pointerFlags uint32
	sourceDevice, hwndTarget                      uintptr
	pixel, himetric, pixelRaw, himetricRaw        point
	time, historyCount                            uint32
	inputData                                     int32
	keyStates                                     uint32
	performanceCount                              uint64
	buttonChangeType                              int32
	_                                             int32 // POINTER_INFO's padding
	touchFlags, touchMask                         uint32
	contact, contactRaw                           [4]int32
	orientation, pressure                         uint32
}

// suppressCursor taps a window of its own with injected touch, after which
// Windows reports the cursor as CURSOR_SUPPRESSED with no handle until the
// mouse moves, the state in which #47's sessions never showed the cursor.
func suppressCursor(t *testing.T) {
	t.Helper()
	const (
		x, y, size                            = 400, 200, 40
		ptTouch, feedbackNone                 = 2, 3 // PT_TOUCH, TOUCH_FEEDBACK_NONE
		inRange, inContact                    = 0x2, 0x4
		pointerDown, pointerUpdate, pointerUp = 0x10000, 0x20000, 0x40000
		cursorSuppressed                      = 0x2 // CURSOR_SUPPRESSED
	)
	if n := unsafe.Sizeof(pointerTouchInfo{}); n != 144 {
		t.Fatalf("pointerTouchInfo is %d bytes, POINTER_TOUCH_INFO 144", n)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	name, _ := syscall.UTF16PtrFromString("STATIC")
	hwnd, _, err := createWindowEx.Call(wsExTopmost|wsExToolWindow|wsExNoActivate,
		uintptr(unsafe.Pointer(name)), 0, wsPopup|wsVisible, x, y, size, size, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatalf("creating the window to touch: %v", err)
	}
	defer destroyWindow.Call(hwnd)
	pump := func() {
		var msg [48]byte
		for {
			if ok, _, _ := peekMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmRemove); ok == 0 {
				return
			}
			dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
	pump()
	time.Sleep(settle)
	if r, _, err := initTouchInjection.Call(1, feedbackNone); r == 0 {
		t.Fatalf("InitializeTouchInjection: %v", err)
	}
	at := point{x + size/2, y + size/2}
	for _, flags := range []uint32{pointerDown | inRange | inContact, pointerUpdate | inRange | inContact, pointerUp} {
		ti := pointerTouchInfo{pointerType: ptTouch, pointerFlags: flags, pixel: at,
			contact: [4]int32{at.X - 2, at.Y - 2, at.X + 2, at.Y + 2}}
		if r, _, err := injectTouchInput.Call(1, uintptr(unsafe.Pointer(&ti))); r == 0 {
			t.Fatalf("InjectTouchInput(%#x): %v", flags, err)
		}
		pump()
		time.Sleep(30 * time.Millisecond)
	}
	var ci struct {
		size, flags uint32
		cursor      uintptr
		at          point
	}
	waitFor(t, "touch to suppress the cursor", func() bool {
		pump()
		ci.size = uint32(unsafe.Sizeof(ci))
		r, _, _ := getCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
		return r != 0 && ci.flags&cursorSuppressed != 0
	})
}

// near reports whether c is within a few levels of r, g, b, the error H.264
// and the range conversions leave in a flat area.
func near(c color.RGBA, r, g, b uint8) bool {
	d := func(x, y uint8) int { return max(int(x)-int(y), int(y)-int(x)) }
	return d(c.R, r) <= 8 && d(c.G, g) <= 8 && d(c.B, b) <= 8
}

func TestWindowsStreamAndCursor(t *testing.T) {
	s := windowsPC(t)
	paint(t, swatchX, swatchY, swatchSize, func(int) uint32 { return swatchB<<16 | swatchG<<8 | swatchR })
	// The session starts with the cursor suppressed, as after touch or pen
	// input, so it must still send the cursor and show it once moved.
	suppressCursor(t)
	cmd, stream := childEnv(t, "LOCALAPPDATA="+s.home, childReal+"=1")
	p := &streamPresenter{sample: image.Pt(swatchX+swatchSize/2, swatchY+swatchSize/2)}
	c, err := client.Connect(stream, client.Config{
		Decoders: realDecoders{}, Presenter: p,
		Width: s.before.Width, Height: s.before.Height, Scale: s.before.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a decoded picture and the cursor", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.frames > 0 && p.shape != nil && p.posSeen
	})

	// With the pointer on the swatch, the swatch's color comes back: the
	// cursor is sent apart from the picture.
	c.Pointer(p.sample.X, p.sample.Y, 0)
	// A timeout says what arrived last, a position elsewhere or a hidden
	// cursor, which tells the injection from the cursor's report apart.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		p.mu.Lock()
		x, y, visible := p.posX, p.posY, p.posVis
		p.mu.Unlock()
		if x == p.sample.X && y == p.sample.Y && visible {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the cursor at %v; it was last at (%d,%d) visible %v", p.sample, x, y, visible)
		}
	}
	p.mu.Lock()
	seen := p.frames
	p.mu.Unlock()
	waitFor(t, "a picture with the pointer on the swatch", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.frames > seen+2
	})
	p.mu.Lock()
	w, h, sh, sampled := p.lastW, p.lastH, *p.shape, p.sampled
	x, y, visible := p.posX, p.posY, p.posVis
	p.mu.Unlock()
	if w != s.before.Width&^1 || h != s.before.Height&^1 {
		t.Fatalf("the picture is %dx%d, want %dx%d", w, h, s.before.Width&^1, s.before.Height&^1)
	}
	if sh.Width <= 0 || sh.Height <= 0 || len(sh.Pixels) != sh.Width*sh.Height*4 {
		t.Fatalf("the cursor's shape is %dx%d in %d bytes", sh.Width, sh.Height, len(sh.Pixels))
	}
	if !near(sampled, swatchR, swatchG, swatchB) {
		t.Errorf("the swatch under the pointer decodes as %v, want about (%d,%d,%d)", sampled, swatchR, swatchG, swatchB)
	}
	t.Logf("picture %dx%d, swatch %v; cursor %dx%d hot (%d,%d) at (%d,%d) visible %v",
		w, h, sampled, sh.Width, sh.Height, sh.HotX, sh.HotY, x, y, visible)

	c.Resize(viewFullHD.Width, viewFullHD.Height, viewFullHD.Scale)
	s.follows(t, viewFullHD)
	waitFor(t, "a picture of the new mode", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.lastW == viewFullHD.Width && p.lastH == viewFullHD.Height
	})
	t.Logf("the session went on at %dx%d", viewFullHD.Width, viewFullHD.Height)
	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.restored(t)
}

func TestWindowsStream60FPS(t *testing.T) {
	s := windowsPC(t)
	paint(t, tickerX, tickerY, tickerSize, func(i int) uint32 { return uint32(i%256)<<8 | uint32(255-i%256) })
	cap, err := capture.New()
	if err != nil {
		t.Fatal(err)
	}
	base, err := encode.New()
	if err != nil {
		t.Fatal(err)
	}
	if caps, err := codec.Encoders(); err == nil {
		t.Logf("encoders, best first: %v", caps)
	}
	timed := &timedEncoders{base: base}
	inj, err := inject.New()
	if err != nil {
		t.Fatal(err)
	}
	cur, err := cursor.New()
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{
		Capturer: cap, Encoders: timed, Injector: inj, Cursor: cur,
		Display: display.NewJournal(s.journal, s.modes),
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			served <- err
			return
		}
		served <- srv.Serve(ctx, conn)
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	p := &streamPresenter{}
	c, err := client.Connect(conn, client.Config{
		Decoders: realDecoders{}, Presenter: p,
		Width: viewFullHD.Width, Height: viewFullHD.Height, Scale: viewFullHD.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.follows(t, viewFullHD)
	waitFor(t, "a picture of the followed mode", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.lastW == viewFullHD.Width && p.lastH == viewFullHD.Height
	})
	t.Logf("the display is %+v", s.mode(t))

	p.mu.Lock()
	start := p.frames
	p.mu.Unlock()
	timed.mu.Lock()
	timed.samples, timed.waitSum, timed.encodeSum = nil, 0, 0
	timed.mu.Unlock()
	begun := time.Now()
	time.Sleep(3 * time.Second)
	elapsed := time.Since(begun)
	p.mu.Lock()
	frames := p.frames - start
	p.mu.Unlock()
	timed.mu.Lock()
	samples := slices.Clone(timed.samples)
	n := max(1, time.Duration(len(samples)))
	wait, enc := timed.waitSum/n, timed.encodeSum/n
	timed.mu.Unlock()

	c.Close()
	if err := <-served; err != nil {
		t.Errorf("Serve: %v", err)
	}
	s.restored(t)

	if len(samples) == 0 {
		t.Fatal("no capture-to-send times")
	}
	slices.Sort(samples)
	var sum time.Duration
	for _, d := range samples {
		sum += d
	}
	ms := func(d time.Duration) time.Duration { return d.Round(100 * time.Microsecond) }
	fps := float64(frames) / elapsed.Seconds()
	t.Logf("%dx%d over loopback TCP: %d frames decoded in %v (%.1f fps); capture to send avg %v (wait %v, encode %v) p50 %v p95 %v max %v (n=%d)",
		viewFullHD.Width, viewFullHD.Height, frames, ms(elapsed), fps,
		ms(sum/time.Duration(len(samples))), ms(wait), ms(enc),
		ms(samples[len(samples)/2]), ms(samples[len(samples)*95/100]), ms(samples[len(samples)-1]), len(samples))
	if fps < 55 {
		t.Errorf("%.1f fps decoded, want about 60", fps)
	}
}

var (
	registerRawInput = user32.NewProc("RegisterRawInputDevices")
	getRawInputData  = user32.NewProc("GetRawInputData")
	setCursorPos     = user32.NewProc("SetCursorPos")
)

// Raw input's values of WinUser.h.
const (
	wmInput                            = 0x00FF
	ridInput, ridevInputSink, ridevRem = 0x10000003, 0x100, 0x1
	moveAbsolute                       = 0x1
	rightButtonDown, rightButtonUp     = 0x4, 0x8
)

// rawEvent is a raw mouse event: RAWMOUSE's usFlags, usButtonFlags and
// motion.
type rawEvent struct {
	flags, buttons uint16
	x, y           int32
}

// rawGame reads raw mouse input, as a game does while it turns its camera,
// and warps the cursor back to a point after every event, as such a game
// does with its hidden cursor.
type rawGame struct {
	thread uintptr
	done   chan struct{}
	mu     sync.Mutex
	events []rawEvent
}

func newRawGame(t *testing.T, center point) *rawGame {
	t.Helper()
	g := &rawGame{done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer close(g.done)
		g.thread, _, _ = getThreadID.Call()
		const hwndMessage = ^uintptr(2) // HWND_MESSAGE
		hwnd, err := create("STATIC", 0, 0, 0, 0, 0, hwndMessage)
		if hwnd == 0 {
			ready <- err
			return
		}
		defer destroyWindow.Call(hwnd)
		device := struct {
			page, usage uint16
			flags       uint32
			target      uintptr
		}{1, 2, ridevInputSink, hwnd}
		if ok, _, err := registerRawInput.Call(uintptr(unsafe.Pointer(&device)), 1, unsafe.Sizeof(device)); ok == 0 {
			ready <- err
			return
		}
		defer func() {
			device.flags, device.target = ridevRem, 0
			registerRawInput.Call(uintptr(unsafe.Pointer(&device)), 1, unsafe.Sizeof(device))
		}()
		setCursorPos.Call(uintptr(center.X), uintptr(center.Y))
		ready <- nil
		var msg struct {
			hwnd          uintptr
			message       uint32
			wParam, param uintptr
			time          uint32
			pt            point
			private       uint32
		}
		for {
			if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
				return
			}
			if msg.message == wmInput {
				var raw struct {
					kind, size     uint32
					device, wParam uintptr
					flags, _       uint16
					buttons, _     uint16
					rawButtons     uint32
					x, y           int32
					extra          uint32
				}
				size := uint32(unsafe.Sizeof(raw))
				n, _, _ := getRawInputData.Call(msg.param, ridInput, uintptr(unsafe.Pointer(&raw)), uintptr(unsafe.Pointer(&size)), 24)
				if int32(n) > 0 && raw.kind == 0 {
					g.mu.Lock()
					g.events = append(g.events, rawEvent{raw.flags, raw.buttons, raw.x, raw.y})
					g.mu.Unlock()
					setCursorPos.Call(uintptr(center.X), uintptr(center.Y))
				}
			}
			dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()
	if err := <-ready; err != nil {
		t.Fatalf("reading raw input: %v", err)
	}
	t.Cleanup(func() {
		postThreadMsg.Call(g.thread, wmQuit, 0, 0)
		<-g.done
	})
	return g
}

// take returns and forgets the events so far.
func (g *rawGame) take() []rawEvent {
	g.mu.Lock()
	defer g.mu.Unlock()
	e := g.events
	g.events = nil
	return e
}

// until waits for an event with button flags, returning every event to it.
func (g *rawGame) until(t *testing.T, what string, buttons uint16) []rawEvent {
	t.Helper()
	var got []rawEvent
	waitFor(t, what, func() bool {
		got = append(got, g.take()...)
		return slices.ContainsFunc(got, func(e rawEvent) bool { return e.buttons&buttons != 0 })
	})
	return got
}

// TestWindowsPointerDelta turns a game's camera with the right button held:
// the game reads raw input and warps its cursor back after every move.
// Deltas reach it as the same relative motion, whatever the warps, between
// the button's press and release; placed moves reach it as absolute
// positions, which such a game reads as jumps.
func TestWindowsPointerDelta(t *testing.T) {
	s := windowsPC(t)
	center := point{int32(s.before.Width / 2), int32(s.before.Height / 2)}
	game := newRawGame(t, center)
	// The server injects on this PC, with no picture, so the test needs no
	// FFmpeg.
	inj, err := inject.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("injecting through %T", inj)
	srv := server.New(server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: inj, Display: noopDisplay{}})
	a, b := net.Pipe()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(context.Background(), b) }()
	c := s.connect(t, a, s.before)
	defer func() { c.Close(); <-served }()
	if !c.CanPointerDelta() {
		t.Fatal("the Windows server does not take deltas")
	}

	c.Pointer(int(center.X), int(center.Y), client.ButtonRight)
	game.until(t, "the right button's press", rightButtonDown)
	time.Sleep(settle)
	game.take()

	const steps, dx, dy = 200, 3, -2
	for range steps {
		c.PointerDelta(dx, dy, client.ButtonRight)
		time.Sleep(time.Millisecond)
	}
	c.PointerDelta(0, 0, 0)
	events := game.until(t, "the right button's release", rightButtonUp)
	var sumX, sumY int32
	for i, e := range events {
		if e.flags&moveAbsolute != 0 {
			t.Errorf("event %d is absolute: %+v", i, e)
		}
		if e.buttons&rightButtonUp != 0 && i != len(events)-1 {
			t.Errorf("the release came before motion: %+v", events[i:])
		}
		sumX += e.x
		sumY += e.y
	}
	if sumX != steps*dx || sumY != steps*dy {
		t.Errorf("raw motion added to %d, %d in %d events, want %d, %d", sumX, sumY, len(events), steps*dx, steps*dy)
	}
	t.Logf("%d deltas reached raw input as %d relative events adding to %d, %d", steps, len(events), sumX, sumY)

	// A placed move, as clients without deltas send, reads as a position.
	c.Pointer(int(center.X)+30, int(center.Y), 0)
	var placed []rawEvent
	waitFor(t, "the placed move", func() bool {
		placed = append(placed, game.take()...)
		return len(placed) > 0
	})
	if !slices.ContainsFunc(placed, func(e rawEvent) bool { return e.flags&moveAbsolute != 0 }) {
		t.Errorf("the placed move reached raw input as %+v, want an absolute position", placed)
	}
	t.Logf("a placed move reached raw input as %+v", placed)
}

var (
	registerClass    = user32.NewProc("RegisterClassExW")
	defWindowProc    = user32.NewProc("DefWindowProcW")
	setCursor        = user32.NewProc("SetCursor")
	getAsyncKeyState = user32.NewProc("GetAsyncKeyState")
)

// newMouselookWindow opens a window that hides the cursor as World of
// Warcraft's mouselook may: SetCursor(NULL) in WM_SETCURSOR while the right
// button is held.
func newMouselookWindow(t *testing.T) {
	t.Helper()
	const wmSetCursor, htClient, vkRButton = 0x20, 1, 2
	arrow, _, _ := user32.NewProc("LoadCursorW").Call(0, 32512)
	proc := syscall.NewCallback(func(hwnd, msg, w, l uintptr) uintptr {
		if msg == wmSetCursor && l&0xFFFF == htClient {
			if held, _, _ := getAsyncKeyState.Call(vkRButton); held&0x8000 != 0 {
				setCursor.Call(0)
			} else {
				setCursor.Call(arrow)
			}
			return 1
		}
		r, _, _ := defWindowProc.Call(hwnd, msg, w, l)
		return r
	})
	done, ready := make(chan struct{}), make(chan error, 1)
	var thread uintptr
	go func() {
		runtime.LockOSThread()
		defer close(done)
		thread, _, _ = getThreadID.Call()
		name, _ := syscall.UTF16PtrFromString("NSGoRemoteMouselook")
		class := struct {
			size, style            uint32
			proc                   uintptr
			clsExtra, wndExtra     int32
			inst, icon, cursor, bg uintptr
			menu, name             *uint16
			iconSm                 uintptr
		}{proc: proc, name: name}
		class.size = uint32(unsafe.Sizeof(class))
		registerClass.Call(uintptr(unsafe.Pointer(&class)))
		hwnd, err := create("NSGoRemoteMouselook", wsOverlappedWindow|wsVisible, windowX, windowY, windowWidth, windowHeight, 0)
		if hwnd == 0 {
			ready <- err
			return
		}
		defer destroyWindow.Call(hwnd)
		setForeground.Call(hwnd)
		ready <- nil
		var msg [48]byte
		for {
			if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
				return
			}
			translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()
	if err := <-ready; err != nil {
		t.Fatalf("creating the mouselook window: %v", err)
	}
	t.Cleanup(func() {
		postThreadMsg.Call(thread, wmQuit, 0, 0)
		<-done
	})
}

// TestWindowsMouselookHidesCursor holds the right button over a window that
// hides the cursor with SetCursor(NULL): the cursor reads hidden, which
// starts the client's relative mode, and visible again on release.
func TestWindowsMouselookHidesCursor(t *testing.T) {
	windowsPC(t)
	newMouselookWindow(t)
	inj, err := inject.New()
	if err != nil {
		t.Fatal(err)
	}
	cur, err := cursor.New()
	if err != nil {
		t.Fatal(err)
	}
	d := inj.(server.PointerDeltaInjector)
	// visible waits for the cursor's report to say want, moving the pointer
	// a pixel at a time so the window hears WM_SETCURSOR.
	visible := func(want bool, buttons server.Buttons) {
		t.Helper()
		var last server.CursorState
		waitFor(t, fmt.Sprintf("the cursor to read visible %v", want), func() bool {
			d.PointerDelta(1, 0, buttons)
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			for {
				st, err := cur.Next(ctx)
				if err != nil {
					return last.Visible == want
				}
				last = st
			}
		})
	}
	inj.Pointer(windowX+windowWidth/2, windowY+windowHeight/2, 0)
	visible(true, 0)
	d.PointerDelta(0, 0, server.ButtonRight)
	visible(false, server.ButtonRight)
	d.PointerDelta(0, 0, 0)
	visible(true, 0)
}

// TestWindowsReleaseAfterBrokenStream breaks the stream while the client
// holds Ctrl and the left button in the edit window: the server releases
// both, which Windows would otherwise keep down.
func TestWindowsReleaseAfterBrokenStream(t *testing.T) {
	s := windowsPC(t)
	const vkLButton, vkLControl = 0x01, 0xA2
	down := func(vk uintptr) bool { r, _, _ := getAsyncKeyState.Call(vk); return r&0x8000 != 0 }
	held := func() (ctrl, left bool) { return down(vkLControl), down(vkLButton) }
	if ctrl, left := held(); ctrl || left {
		t.Skipf("Ctrl (%v) or the left button (%v) is already held on this PC", ctrl, left)
	}
	e := newEditor(t)
	// The server injects on this PC, with no picture, so the test needs no
	// FFmpeg.
	inj, err := inject.New()
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: inj, Display: noopDisplay{}})
	a, b := net.Pipe()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(context.Background(), b) }()
	in := &input{t: t, c: s.connect(t, a, s.before), e: e}
	target := point{windowX + windowWidth/2, windowY + windowHeight/2}
	in.click(target, 1, client.ButtonLeft)
	waitFor(t, "the edit window to come to the front", e.front)

	in.pointer(target, client.ButtonLeft)
	in.c.Key(inject.KeyLeftCtrl, true)
	waitFor(t, "Ctrl and the left button to be held", func() bool { ctrl, left := held(); return ctrl && left })

	a.Close()
	select {
	case err := <-served:
		if err == nil {
			t.Error("Serve returned nil for a broken stream")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the session outlived its broken stream")
	}
	waitFor(t, "Ctrl and the left button to be released", func() bool { ctrl, left := held(); return !ctrl && !left })
}
