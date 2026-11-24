//go:build darwin

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oneo-me/nsgo-remote/client"
	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/internal/inject"
	"github.com/oneo-me/nsgo-remote/internal/macos"
)

// macOSTest runs the tests that drive this Mac: they type into TextEdit,
// move the pointer and change the main display's mode.
const macOSTest = "NSGO_REMOTE_MACOS"

// system is the main display's backend and its mode before the tests, with
// the journal of the servers the tests start.
type system struct {
	modes   display.Backend
	id      string
	before  display.Mode
	home    string
	journal string
}

func macOS(t *testing.T) *system {
	if os.Getenv(macOSTest) == "" {
		t.Skipf("set %s=1 to type, click and change display modes on this Mac", macOSTest)
	}
	modes, err := display.New()
	if err != nil {
		t.Fatal(err)
	}
	s := &system{modes: modes, home: t.TempDir()}
	s.journal = filepath.Join(s.home, "Library", "Application Support", "nsgo-remote", "display-journal.json")
	s.id, s.before = s.main(t)
	t.Cleanup(func() {
		if _, m := s.main(t); m != s.before {
			t.Errorf("the tests left the display at %+v; setting %+v back", m, s.before)
			s.modes.Set(s.id, s.before)
		}
	})
	return s
}

// main returns the main display's ID and mode: the one whose mode the
// servers change, or the only one.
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
	return childEnv(t, "serve --stdio", "HOME="+s.home)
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

// follows waits until the main display has view's size and scale.
func (s *system) follows(t *testing.T, view display.Mode) {
	t.Helper()
	waitFor(t, fmt.Sprintf("the display to follow %dx%d@%g", view.Width, view.Height, view.Scale), func() bool {
		m := s.mode(t)
		return m.Width == view.Width && m.Height == view.Height && m.Scale == view.Scale
	})
}

func (s *system) restored(t *testing.T) {
	t.Helper()
	waitFor(t, "the display to be restored", func() bool { return s.mode(t) == s.before && !exists(s.journal) })
}

// The views are modes of a 14-inch MacBook Pro's display: one HiDPI, one at
// scale 1, neither its default.
var (
	viewHiDPI = display.Mode{Width: 2560, Height: 1600, Scale: 2}
	viewLarge = display.Mode{Width: 1920, Height: 1200, Scale: 1}
)

func TestMacOSFollowAndEnd(t *testing.T) {
	s := macOS(t)
	cmd, stream := s.serve(t)
	c := s.connect(t, stream, viewHiDPI)
	s.follows(t, viewHiDPI)
	if !exists(s.journal) {
		t.Fatal("the display changed without a journal")
	}
	c.Resize(viewLarge.Width, viewLarge.Height, viewLarge.Scale)
	s.follows(t, viewLarge)
	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.restored(t)
}

func TestMacOSRestoreAfterBrokenStream(t *testing.T) {
	s := macOS(t)
	cmd, stream := s.serve(t)
	s.connect(t, stream, viewHiDPI)
	s.follows(t, viewHiDPI)
	stream.Close()
	cmd.Wait()
	s.restored(t)
}

func TestMacOSRestoreAfterKill(t *testing.T) {
	s := macOS(t)
	cmd, stream := s.serve(t)
	s.connect(t, stream, viewHiDPI)
	s.follows(t, viewHiDPI)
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

// textEdit runs AppleScript in TextEdit and returns its result.
func textEdit(t *testing.T, script string) string {
	t.Helper()
	out, err := exec.Command("osascript", "-e", `tell application "TextEdit" to `+script).Output()
	if err != nil {
		t.Fatalf("TextEdit: %s: %v", script, err)
	}
	return strings.TrimSuffix(string(out), "\n") // osascript ends its result with one
}

func clipboard(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("pbpaste").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// frontmost reports whether TextEdit takes the keys, so the test never types
// into another app.
func frontmost(t *testing.T) bool {
	t.Helper()
	out, err := exec.Command("sh", "-c", `lsappinfo info -only bundleid "$(lsappinfo front)"`).Output()
	return err == nil && strings.Contains(string(out), `"com.apple.TextEdit"`)
}

// input is a session whose view is the display's own mode, so the display
// stays as it is, with helpers to send input in the display's points.
type input struct {
	t     *testing.T
	c     *client.Session
	scale float64
}

// front stops the test unless TextEdit is in front, so it never types or
// clicks into another app someone brought forward.
func (in *input) front() {
	in.t.Helper()
	if !frontmost(in.t) {
		in.t.Fatal("TextEdit lost the front; stopping before typing elsewhere")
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

func (in *input) pointer(x, y float64, b client.Buttons) {
	in.front()
	in.c.Pointer(int(x*in.scale), int(y*in.scale), b)
	time.Sleep(15 * time.Millisecond)
}

func (in *input) text(s string) {
	in.front()
	in.c.Text(s)
}

func (in *input) click(x, y float64, n int) {
	for range n {
		in.pointer(x, y, client.ButtonLeft)
		in.pointer(x, y, 0)
	}
	time.Sleep(300 * time.Millisecond)
}

// copied copies the selection and returns it.
func (in *input) copied() string {
	in.t.Helper()
	exec.Command("sh", "-c", "printf '' | pbcopy").Run()
	in.chord(inject.KeyLeftGUI, inject.KeyC)
	var got string
	waitFor(in.t, "the copy", func() bool { got = clipboard(in.t); return got != "" })
	return got
}

// window returns the front TextEdit window's center and height in points.
func window(t *testing.T) (x, y, h float64) {
	t.Helper()
	var b [4]float64
	for i, f := range strings.Split(textEdit(t, "get bounds of front window"), ", ") {
		b[i], _ = strconv.ParseFloat(f, 64)
	}
	return (b[0] + b[2]) / 2, (b[1] + b[3]) / 2, b[3] - b[1]
}

// lineAt triple-clicks the line at x, y and returns its number.
func (in *input) lineAt(x, y float64) int {
	in.t.Helper()
	in.click(x, y, 3)
	line := strings.TrimSpace(in.copied())
	n, err := strconv.Atoi(strings.TrimPrefix(line, "line "))
	if err != nil {
		in.t.Fatalf("a triple click selected %q, want a line", line)
	}
	return n
}

// useABC selects the ABC keyboard layout until the test ends, so an input
// method never composes the keys the test types.
func useABC(t *testing.T) {
	var (
		current func() uintptr
		list    func(filter uintptr, all bool) uintptr
		sel     func(source uintptr) int32
		idKey   uintptr
	)
	if err := macos.Load(); err != nil {
		t.Fatal(err)
	}
	carbon, err := macos.Open("Carbon")
	if err == nil {
		err = macos.Bind(carbon, map[string]any{
			"TISCopyCurrentKeyboardInputSource": &current,
			"TISCreateInputSourceList":          &list,
			"TISSelectInputSource":              &sel,
		}, map[string]*uintptr{"kTISPropertyInputSourceID": &idKey})
	}
	if err != nil {
		t.Fatal(err)
	}
	old := current()
	t.Cleanup(func() { sel(old); macos.CFRelease(old) })
	id := macos.CFString("com.apple.keylayout.ABC")
	defer macos.CFRelease(id)
	filter := macos.CFDictionaryCreate(0, &idKey, &id, 1, macos.KCFTypeDictKeyCallbacks, macos.KCFTypeDictValCallbacks)
	defer macos.CFRelease(filter)
	sources := list(filter, false)
	if sources == 0 || macos.CFArrayGetCount(sources) == 0 {
		t.Skip("the ABC keyboard layout is not installed")
	}
	defer macos.CFRelease(sources)
	if e := sel(macos.CFArrayGetValueAtIndex(sources, 0)); e != 0 {
		t.Fatalf("selecting the ABC layout failed with %d", e)
	}
}

func TestMacOSInput(t *testing.T) {
	s := macOS(t)
	clip := clipboard(t)
	t.Cleanup(func() {
		cmd := exec.Command("pbcopy")
		cmd.Stdin = strings.NewReader(clip)
		cmd.Run()
	})
	textEdit(t, "activate")
	textEdit(t, "make new document")
	t.Cleanup(func() { textEdit(t, "close front document saving no") })
	waitFor(t, "TextEdit to come to the front", func() bool { return frontmost(t) })
	useABC(t)
	time.Sleep(500 * time.Millisecond)

	_, stream := s.serve(t)
	in := &input{t: t, c: s.connect(t, stream, s.before), scale: s.before.Scale}
	defer in.c.Close()
	text := func() string { return textEdit(t, "get text of front document") }
	typed := func(want string) {
		t.Helper()
		var got string
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if got = text(); got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("TextEdit holds %q, want %q", got, want)
			}
		}
	}
	in.chord(inject.KeyLeftShift, inject.KeyH)
	in.keys(inject.KeyE, inject.KeyL, inject.KeyL, inject.KeyO, inject.KeySpace)
	in.text("世界 🙂")
	in.keys(inject.KeyEnter)
	typed("Hello 世界 🙂\n")

	in.keys(inject.KeyLeft, inject.KeyLeft, inject.KeyBackspace)
	in.chord(inject.KeyRightShift, inject.Key1)
	typed("Hello 世界!🙂\n")

	in.chord(inject.KeyLeftGUI, inject.KeyA)
	if got := in.copied(); got != "Hello 世界!🙂\n" {
		t.Errorf("⌘A ⌘C copied %q", got)
	}
	in.keys(inject.KeyBackspace)
	typed("")

	var lines strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&lines, "line %d\n", i)
	}
	in.text(lines.String())
	typed(lines.String())
	in.chord(inject.KeyLeftGUI, inject.KeyUp)
	time.Sleep(300 * time.Millisecond)

	x, y, h := window(t)
	in.pointer(x, y, 0)
	at := in.lineAt(x, y)
	if at < 2 || at > 100 {
		t.Fatalf("the window's middle is line %d, want one near the top", at)
	}

	in.click(x, y, 2)
	if got := in.copied(); got != "line" && got != strconv.Itoa(at) {
		t.Errorf("a double click selected %q, want a word of line %d", got, at)
	}

	in.pointer(x, y-h/4, client.ButtonLeft)
	for i := 1; i <= 10; i++ {
		in.pointer(x, y-h/4+float64(i)*h/20, client.ButtonLeft)
	}
	in.pointer(x, y+h/4, 0)
	time.Sleep(300 * time.Millisecond)
	if got := in.copied(); strings.Count(got, "\n") < 3 {
		t.Errorf("a drag over half the window selected %q, want lines", got)
	}

	in.pointer(x, y, 0)
	in.front()
	for range 10 {
		in.c.Wheel(0, -120)
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	down := in.lineAt(x, y)
	if down <= at {
		t.Errorf("after scrolling down the middle is line %d, want one below %d", down, at)
	}
	in.front()
	for range 10 {
		in.c.Wheel(0, 120)
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	if up := in.lineAt(x, y); up >= down {
		t.Errorf("after scrolling up the middle is line %d, want one above %d", up, down)
	}
	t.Logf("10 notches scroll %d lines", down-at)

	in.chord(inject.KeyLeftGUI, inject.KeyA)
	in.keys(inject.KeyBackspace)
	typed("")
}
