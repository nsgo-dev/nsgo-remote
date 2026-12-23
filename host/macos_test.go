//go:build darwin && !ios

package host

import (
	"context"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/cursor"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/encode"
	"github.com/nsgo-dev/nsgo-remote/internal/inject"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
	"github.com/nsgo-dev/nsgo-remote/server"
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

// serve starts the server in a process of its own, on the displays' own
// modes, with its journal in the test's home.
func (s *system) serve(t *testing.T) (*exec.Cmd, net.Conn) {
	return childEnv(t, "HOME="+s.home, childNoVirtual+"=1")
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

func TestMacOSStreamAndCursor(t *testing.T) {
	s := macOS(t)
	cmd, stream := childEnv(t, "HOME="+s.home, childReal+"=1", childNoVirtual+"=1")
	p := &streamPresenter{}
	c, err := client.Connect(stream, client.Config{
		Decoders:  realDecoders{},
		Presenter: p,
		Width:     s.before.Width,
		Height:    s.before.Height,
		Scale:     s.before.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, "initial decoded frame and cursor", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.frames > 0 && p.shape != nil && p.posSeen
	})

	p.mu.Lock()
	gotW, gotH := p.lastW, p.lastH
	sh := *p.shape
	posX, posY, posVis := p.posX, p.posY, p.posVis
	p.mu.Unlock()

	if gotW != s.before.Width&^1 || gotH != s.before.Height&^1 {
		t.Fatalf("initial decoded picture %dx%d, want %dx%d", gotW, gotH, s.before.Width&^1, s.before.Height&^1)
	}
	if sh.Width <= 0 || sh.Height <= 0 || len(sh.Pixels) != sh.Width*sh.Height*4 {
		t.Fatalf("invalid cursor shape %dx%d (%d bytes)", sh.Width, sh.Height, len(sh.Pixels))
	}
	t.Logf("initial picture %dx%d, cursor shape %dx%d hot=(%d,%d) at (%d,%d) visible=%v",
		gotW, gotH, sh.Width, sh.Height, sh.HotX, sh.HotY, posX, posY, posVis)

	// Change display mode mid-session and verify the stream picks up the new
	// dimensions without restarting the session.
	c.Resize(viewLarge.Width, viewLarge.Height, viewLarge.Scale)
	s.follows(t, viewLarge)
	waitFor(t, "decoded picture after display mode change", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.lastW == viewLarge.Width&^1 && p.lastH == viewLarge.Height&^1
	})
	t.Logf("picked up mode change mid-session: %dx%d", viewLarge.Width&^1, viewLarge.Height&^1)

	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.restored(t)
}

// startTickerWindow opens a tiny borderless non-activating window that
// repaints at 120 Hz so ScreenCaptureKit receives continuous screen changes.
func startTickerWindow(t *testing.T) {
	t.Helper()
	const script = `
import AppKit
let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let win = NSWindow(
    contentRect: NSRect(x: 40, y: 40, width: 64, height: 64),
    styleMask: [.borderless],
    backing: .buffered,
    defer: false
)
win.level = .floating
win.ignoresMouseEvents = true
win.orderFrontRegardless()
var i = 0
Timer.scheduledTimer(withTimeInterval: 1.0 / 120.0, repeats: true) { _ in
    i &+= 1
    let v = CGFloat(i % 256) / 255.0
    win.backgroundColor = NSColor(calibratedRed: v, green: 1.0 - v, blue: 0.5, alpha: 1.0)
}
app.run()
`
	cmd := exec.Command("swift", "-e", script)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start ticker window: %v", err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	time.Sleep(800 * time.Millisecond)
}

func TestMacOSStream60FPS(t *testing.T) {
	s := macOS(t)
	startTickerWindow(t)

	capBackend, err := capture.New()
	if err != nil {
		t.Fatal(err)
	}
	encBase, err := encode.New()
	if err != nil {
		t.Fatal(err)
	}
	encTimed := &timedEncoders{base: encBase}
	injBackend, err := inject.New()
	if err != nil {
		t.Fatal(err)
	}
	curBackend, err := cursor.New()
	if err != nil {
		t.Fatal(err)
	}

	journal := display.NewJournal(s.journal, s.modes)
	srv := server.New(server.Config{
		Capturer: capBackend,
		Encoders: encTimed,
		Injector: injBackend,
		Display:  journal,
		Cursor:   curBackend,
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	srvCtx, srvCancel := context.WithCancel(context.Background())
	defer srvCancel()
	srvErr := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			srvErr <- err
			return
		}
		srvErr <- srv.Serve(srvCtx, conn)
	}()

	cliConn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	p := &streamPresenter{}
	c, err := client.Connect(cliConn, client.Config{
		Decoders:  realDecoders{},
		Presenter: p,
		Width:     viewLarge.Width,
		Height:    viewLarge.Height,
		Scale:     viewLarge.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.follows(t, viewLarge)

	// Warm up until the display mode's decoded frame arrives, then measure for 2 seconds.
	waitFor(t, "warmup frame", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.frames > 0 && p.lastW == viewLarge.Width&^1 && p.lastH == viewLarge.Height&^1
	})
	p.mu.Lock()
	startFrames := p.frames
	p.mu.Unlock()
	encTimed.mu.Lock()
	encTimed.samples = nil
	encTimed.waitSum = 0
	encTimed.encodeSum = 0
	encTimed.mu.Unlock()

	start := time.Now()
	time.Sleep(2 * time.Second)
	elapsed := time.Since(start)

	p.mu.Lock()
	gotFrames := p.frames - startFrames
	w, h := p.lastW, p.lastH
	p.mu.Unlock()

	encTimed.mu.Lock()
	samples := slices.Clone(encTimed.samples)
	waitAvg := encTimed.waitSum / max(1, time.Duration(len(samples)))
	encAvg := encTimed.encodeSum / max(1, time.Duration(len(samples)))
	encTimed.mu.Unlock()

	c.Close()
	if err := <-srvErr; err != nil {
		t.Errorf("Serve: %v", err)
	}
	s.restored(t)

	fps := float64(gotFrames) / elapsed.Seconds()
	if len(samples) == 0 {
		t.Fatal("no capture-to-send samples recorded")
	}
	slices.Sort(samples)
	var sum time.Duration
	for _, d := range samples {
		sum += d
	}
	avg := sum / time.Duration(len(samples))
	p50 := samples[len(samples)/2]
	p95 := samples[(len(samples)*95)/100]
	t.Logf("%dx%d over loopback TCP: %d decoded frames in %v (%.1f fps); capture-to-send: avg=%v (wait=%v encode=%v) p50=%v p95=%v max=%v (n=%d)",
		w, h, gotFrames, elapsed.Round(time.Millisecond), fps,
		avg.Round(100*time.Microsecond), waitAvg.Round(100*time.Microsecond), encAvg.Round(100*time.Microsecond),
		p50.Round(100*time.Microsecond), p95.Round(100*time.Microsecond), samples[len(samples)-1].Round(100*time.Microsecond), len(samples))

	if fps < 55 {
		t.Errorf("decoded frame rate = %.1f fps, want ~60 fps (>= 55)", fps)
	}
}

// TestMacOSPointerDelta moves the visible pointer by deltas: it lands as
// far from where it was as the deltas add up to, buttons and all.
func TestMacOSPointerDelta(t *testing.T) {
	s := macOS(t)
	inj, err := inject.New()
	if err != nil {
		t.Skip(err)
	}
	cur, err := cursor.New()
	if err != nil {
		t.Fatal(err)
	}
	d, ok := inj.(server.PointerDeltaInjector)
	if !ok {
		t.Fatal("the macOS injector takes no deltas")
	}
	at := func() (int, int) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		var x, y int
		for {
			st, err := cur.Next(ctx)
			if err != nil {
				return x, y
			}
			x, y = st.X, st.Y
		}
	}
	x0, y0 := s.before.Width/2, s.before.Height/2
	inj.Pointer(x0, y0, 0)
	time.Sleep(100 * time.Millisecond)
	sx, sy := at()
	for range 20 {
		d.PointerDelta(6, -4, 0)
	}
	time.Sleep(100 * time.Millisecond)
	ex, ey := at()
	if dx, dy := ex-sx, ey-sy; math.Abs(float64(dx-120)) > 2 || math.Abs(float64(dy+80)) > 2 {
		t.Errorf("20 deltas of 6, -4 pixels moved the pointer from %d,%d to %d,%d, by %d, %d; want about 120, -80", sx, sy, ex, ey, dx, dy)
	}
}

// TestMacOSReleaseAfterBrokenStream breaks the stream while the client
// holds Control and the left button in TextEdit: the server releases both.
func TestMacOSReleaseAfterBrokenStream(t *testing.T) {
	s := macOS(t)
	var (
		flagsState  func(state int32) uint64
		buttonState func(state int32, button uint32) bool
	)
	if err := macos.Load(); err != nil {
		t.Fatal(err)
	}
	if err := macos.Bind(macos.CoreGraphics, map[string]any{
		"CGEventSourceFlagsState":  &flagsState,
		"CGEventSourceButtonState": &buttonState,
	}, nil); err != nil {
		t.Fatal(err)
	}
	const hidSystemState, flagControl = 1, 0x40000
	held := func() (ctrl, left bool) {
		return flagsState(hidSystemState)&flagControl != 0, buttonState(hidSystemState, 0)
	}
	if ctrl, left := held(); ctrl || left {
		t.Skipf("Control (%v) or the left button (%v) is already held on this Mac", ctrl, left)
	}
	textEdit(t, "activate")
	textEdit(t, "make new document")
	t.Cleanup(func() { textEdit(t, "close front document saving no") })
	waitFor(t, "TextEdit to come to the front", func() bool { return frontmost(t) })
	x, y, _ := window(t)

	// The server injects on this Mac, with no picture, so the test needs no
	// FFmpeg.
	inj, err := inject.New()
	if err != nil {
		t.Skip(err)
	}
	srv := server.New(server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: inj, Display: noopDisplay{}})
	a, b := net.Pipe()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(context.Background(), b) }()
	in := &input{t: t, c: s.connect(t, a, s.before), scale: s.before.Scale}
	in.pointer(x, y, client.ButtonLeft)
	in.c.Key(inject.KeyLeftCtrl, true)
	waitFor(t, "Control and the left button to be held", func() bool { ctrl, left := held(); return ctrl && left })

	a.Close()
	select {
	case err := <-served:
		if err == nil {
			t.Error("Serve returned nil for a broken stream")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the session outlived its broken stream")
	}
	waitFor(t, "Control and the left button to be released", func() bool { ctrl, left := held(); return !ctrl && !left })
}
