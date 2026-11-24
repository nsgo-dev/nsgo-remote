//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/oneo-me/nsgo-remote/client"
	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/internal/inject"
	"github.com/oneo-me/nsgo-remote/internal/windows"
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

// serve starts nsgo-remote serve --stdio on the system, with its journal in
// the test's home.
func (s *system) serve(t *testing.T) (*exec.Cmd, *pipes) {
	return childEnv(t, "serve --stdio", "LOCALAPPDATA="+s.home)
}

func (s *system) connect(t *testing.T, stream *pipes, view display.Mode) *client.Session {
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
