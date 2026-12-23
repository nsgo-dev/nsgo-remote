//go:build linux && !android

package host

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/cursor"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/encode"
	"github.com/nsgo-dev/nsgo-remote/internal/inject"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// linuxTest runs the tests that drive this Linux session on Hyprland: they
// type and click into foot terminals, bind a shortcut and change the
// output's mode and scale.
const linuxTest = "NSGO_REMOTE_LINUX"

// system is the primary output's backend and its mode before the tests,
// with the journal of the servers the tests start.
type system struct {
	modes   display.Backend
	id      string
	before  display.Mode
	home    string
	journal string
}

func linux(t *testing.T) *system {
	if os.Getenv(linuxTest) == "" {
		t.Skipf("set %s=1 to type, click and change display modes on this Hyprland session", linuxTest)
	}
	if os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") == "" {
		dirs, _ := filepath.Glob(filepath.Join(runtimeDir(), "hypr", "*"))
		if len(dirs) != 1 {
			t.Skipf("the tests need one Hyprland instance, not %d", len(dirs))
		}
		t.Setenv("HYPRLAND_INSTANCE_SIGNATURE", filepath.Base(dirs[0]))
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
			t.Errorf("the tests left the output at %+v; setting %+v back", m, s.before)
			s.modes.Set(s.id, s.before)
		}
	})
	return s
}

func runtimeDir() string {
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return d
	}
	return fmt.Sprintf("/run/user/%d", os.Getuid())
}

// main returns the only output's name and mode.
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
		t.Skipf("the tests need one output, not %d", len(modes))
	}
	for id, m := range modes {
		return id, m
	}
	return "", display.Mode{}
}

func (s *system) mode(t *testing.T) display.Mode { _, m := s.main(t); return m }

// serve starts the server in a process of its own, on the displays' own
// modes, with its journal in the test's state directory. It inherits no
// WAYLAND_DISPLAY over SSH, so it finds the compositor as a server started
// over SSH does.
func (s *system) serve(t *testing.T) (*exec.Cmd, net.Conn) {
	return childEnv(t, "XDG_STATE_HOME="+s.home, childNoVirtual+"=1")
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

func (s *system) follows(t *testing.T, view display.Mode) {
	t.Helper()
	waitFor(t, fmt.Sprintf("the output to follow %dx%d@%g", view.Width, view.Height, view.Scale), func() bool {
		m := s.mode(t)
		return m.Width == view.Width && m.Height == view.Height && m.Scale == view.Scale
	})
}

func (s *system) restored(t *testing.T) {
	t.Helper()
	waitFor(t, "the output to be restored", func() bool { return s.mode(t) == s.before && !exists(s.journal) })
}

// The views are a 1080p monitor's: a smaller mode, and its own at a scale
// of 1.5.
var (
	viewSmall  = display.Mode{Width: 1280, Height: 720, Scale: 1}
	viewScaled = display.Mode{Width: 1920, Height: 1080, Scale: 1.5}
)

func TestLinuxFollowAndEnd(t *testing.T) {
	s := linux(t)
	cmd, stream := s.serve(t)
	c := s.connect(t, stream, viewSmall)
	s.follows(t, viewSmall)
	if !exists(s.journal) {
		t.Fatal("the output changed without a journal")
	}
	c.Resize(viewScaled.Width, viewScaled.Height, viewScaled.Scale)
	s.follows(t, viewScaled)
	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.restored(t)
}

func TestLinuxRestoreAfterBrokenStream(t *testing.T) {
	s := linux(t)
	cmd, stream := s.serve(t)
	s.connect(t, stream, viewSmall)
	s.follows(t, viewSmall)
	stream.Close()
	cmd.Wait()
	s.restored(t)
}

func TestLinuxRestoreAfterKill(t *testing.T) {
	s := linux(t)
	cmd, stream := s.serve(t)
	s.connect(t, stream, viewScaled)
	s.follows(t, viewScaled)
	cmd.Process.Kill()
	cmd.Wait()
	if !exists(s.journal) {
		t.Fatal("the killed server left no journal")
	}
	if m := s.mode(t); m.Scale != viewScaled.Scale {
		t.Fatalf("after the kill the output is %+v, want it still following", m)
	}
	_, stream = s.serve(t)
	s.restored(t)
	stream.Close()
}

// hyprctl runs hyprctl with args and returns its output.
func hyprctl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("hyprctl", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("hyprctl %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// lua runs Lua in Hyprland, whose strings take Go's quoting.
func lua(t *testing.T, format string, args ...any) {
	t.Helper()
	if out := hyprctl(t, "eval", fmt.Sprintf(format, args...)); strings.TrimSpace(out) != "ok" {
		t.Fatalf("hyprctl eval: %s", out)
	}
}

// wl runs a wl-clipboard command on the session's compositor. wl-copy
// stays to serve the clipboard, keeping its output open, so only
// wl-paste's is read.
func wl(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = append(os.Environ(), "WAYLAND_DISPLAY="+waylandDisplay(t))
	cmd.Stdin = strings.NewReader(stdin)
	if args[0] == "wl-copy" {
		cmd.Run()
		return ""
	}
	out, _ := cmd.Output()
	return string(out)
}

func waylandDisplay(t *testing.T) string {
	if d := os.Getenv("WAYLAND_DISPLAY"); d != "" {
		return d
	}
	socks, _ := filepath.Glob(filepath.Join(runtimeDir(), "wayland-[0-9]"))
	if len(socks) == 0 {
		t.Fatal("no Wayland socket")
	}
	return filepath.Base(socks[0])
}

// window is a foot terminal the test runs a script in, floating over the
// other windows.
type window struct {
	t     *testing.T
	s     *system
	c     *client.Session
	appID string
	out   string
}

// foot opens a foot terminal running script, with $OUT naming a file the
// script may write, and waits for it to take the focus.
func (s *system) foot(t *testing.T, c *client.Session, name, script string) *window {
	t.Helper()
	dir := t.TempDir()
	w := &window{t: t, s: s, c: c, appID: "nsgo-remote-test-" + name, out: filepath.Join(dir, "out")}
	path := filepath.Join(dir, "script.sh")
	script = fmt.Sprintf("echo $$ > %s/pid\nOUT=%s\n%s", dir, w.out, script)
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	lua(t, "hl.exec_cmd(%s)", strconv.Quote(fmt.Sprintf("[float; size 1000 700; center] foot --app-id %s sh %s", w.appID, path)))
	t.Cleanup(func() {
		if pid, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
			exec.Command("kill", strings.TrimSpace(string(pid))).Run()
		}
	})
	waitFor(t, "foot to take the focus", w.focused)
	time.Sleep(500 * time.Millisecond)
	return w
}

type hyprWindow struct {
	Class string `json:"class"`
	At    [2]int `json:"at"`
	Size  [2]int `json:"size"`
}

func (w *window) focused() bool {
	out, err := exec.Command("hyprctl", "activewindow", "-j").Output()
	var win hyprWindow
	return err == nil && json.Unmarshal(out, &win) == nil && win.Class == w.appID
}

// front stops the test unless the window has the focus, so it never types
// or clicks into another window someone brought forward.
func (w *window) front() {
	w.t.Helper()
	if !w.focused() {
		w.t.Fatal("foot lost the focus; stopping before typing elsewhere")
	}
}

// center returns the window's center and size in the picture's pixels.
func (w *window) center() (x, y, width, height int) {
	w.t.Helper()
	var win hyprWindow
	if err := json.Unmarshal([]byte(hyprctl(w.t, "activewindow", "-j")), &win); err != nil {
		w.t.Fatal(err)
	}
	scale := w.s.before.Scale
	px := func(v int) int { return int(float64(v) * scale) }
	return px(win.At[0] + win.Size[0]/2), px(win.At[1] + win.Size[1]/2), px(win.Size[0]), px(win.Size[1])
}

func (w *window) keys(usages ...inject.Usage) {
	w.front()
	for _, u := range usages {
		w.c.Key(u, true)
		w.c.Key(u, false)
	}
}

// chord presses keys in order and releases them in reverse.
func (w *window) chord(usages ...inject.Usage) {
	w.front()
	for _, u := range usages {
		w.c.Key(u, true)
	}
	for i := len(usages) - 1; i >= 0; i-- {
		w.c.Key(usages[i], false)
	}
}

func (w *window) text(s string) {
	w.front()
	w.c.Text(s)
}

func (w *window) pointer(x, y int, b client.Buttons) {
	w.front()
	w.c.Pointer(x, y, b)
	time.Sleep(15 * time.Millisecond)
}

func (w *window) click(x, y int, b client.Buttons, n int) {
	for range n {
		w.pointer(x, y, b)
		w.pointer(x, y, 0)
	}
	time.Sleep(300 * time.Millisecond)
}

func (w *window) wheel(dx, dy, notches int) {
	w.front()
	for range notches {
		w.c.Wheel(dx, dy)
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
}

// wrote waits until the script's file holds want, failing with what it holds.
func (w *window) wrote(want string) {
	w.t.Helper()
	var got string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		data, _ := os.ReadFile(w.out)
		if got = string(data); got == want {
			return
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("foot sent %q, want %q", got, want)
		}
	}
}

// raw is a script that writes the terminal's input, byte for byte, to $OUT.
const raw = "stty raw -echo\nexec cat > \"$OUT\"\n"

func TestLinuxKeys(t *testing.T) {
	s := linux(t)
	_, stream := s.serve(t)
	c := s.connect(t, stream, s.before)
	defer c.Close()

	clip := wl(t, "", "wl-paste", "--no-newline")
	t.Cleanup(func() { wl(t, clip, "wl-copy") })
	wl(t, "pasted", "wl-copy")
	bound := filepath.Join(t.TempDir(), "bound")
	lua(t, "hl.bind(%q, hl.dsp.exec_cmd(%s))", "SUPER + CTRL + SHIFT + F12", strconv.Quote("touch "+bound))
	t.Cleanup(func() { lua(t, "hl.unbind(%q)", "SUPER + CTRL + SHIFT + F12") })

	w := s.foot(t, c, "keys", raw)
	w.chord(inject.KeyLeftShift, inject.KeyH)
	w.keys(inject.KeyE, inject.KeyL, inject.KeyL, inject.KeyO, inject.KeySpace)
	w.text("世界 🙂")
	w.keys(inject.KeyEnter)
	want := "Hello 世界 🙂\r"
	w.wrote(want)

	w.keys(inject.KeyLeft, inject.KeyBackspace, inject.KeyTab)
	w.chord(inject.KeyRightShift, inject.Key1)
	w.keys(inject.Keypad1)
	want += "\x1b[D\x7f\t!1"
	w.wrote(want)

	w.chord(inject.KeyLeftCtrl, inject.KeyC)
	w.chord(inject.KeyRightAlt, inject.KeyX)
	w.chord(inject.KeyLeftCtrl, inject.KeyLeftShift, inject.KeyV)
	want += "\x03\x1bxpasted"
	w.wrote(want)

	w.text("line 1\nline 2\n")
	want += "line 1\rline 2\r"
	w.wrote(want)

	w.chord(inject.KeyRightGUI, inject.KeyLeftCtrl, inject.KeyLeftShift, inject.KeyF12)
	waitFor(t, "Super+Ctrl+Shift+F12 to run Hyprland's binding", func() bool { return exists(bound) })
	w.keys(inject.KeyA)
	w.wrote(want + "a")
}

// sgr finds xterm's SGR mouse reports.
var sgr = regexp.MustCompile(`\x1b\[<(\d+);(\d+);(\d+)([Mm])`)

type report struct {
	button, x, y int
	press        bool
}

func (w *window) reports(n int) []report {
	w.t.Helper()
	var got []report
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		data, _ := os.ReadFile(w.out)
		got = got[:0]
		for _, m := range sgr.FindAllStringSubmatch(string(data), -1) {
			b, _ := strconv.Atoi(m[1])
			x, _ := strconv.Atoi(m[2])
			y, _ := strconv.Atoi(m[3])
			got = append(got, report{b, x, y, m[4] == "M"})
		}
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("foot reported %+v, want %d reports", got, n)
		}
	}
}

func TestLinuxPointer(t *testing.T) {
	s := linux(t)
	_, stream := s.serve(t)
	c := s.connect(t, stream, s.before)
	defer c.Close()

	// Button-event tracking in SGR pixels reports presses, releases, drags
	// and the wheel at the pointer's pixel in the terminal.
	w := s.foot(t, c, "pointer", "printf '\\033[?1002h\\033[?1006h\\033[?1016h'\n"+raw)
	x, y, _, _ := w.center()
	scale := s.before.Scale
	w.pointer(x, y, 0)
	w.click(x, y, client.ButtonLeft, 1)
	w.click(x+120, y+60, client.ButtonRight, 1)
	w.click(x, y, client.ButtonMiddle, 1)
	w.pointer(x, y, client.ButtonLeft)
	for i := 1; i <= 10; i++ {
		w.pointer(x+i*15, y, client.ButtonLeft)
	}
	w.pointer(x+150, y, 0)
	w.wheel(0, 120, 1)
	w.wheel(0, -120, 1)
	w.wheel(120, 0, 1)
	w.wheel(-120, 0, 1)

	got := w.reports(6 + 2 + 5)
	at := got[0]
	check := func(i int, r report, button int, press bool, dx, dy float64) {
		t.Helper()
		near := func(a int, b float64) bool { return math.Abs(float64(a)-b*scale) <= 2 }
		if r.button != button || r.press != press || !near(r.x-at.x, dx) || !near(r.y-at.y, dy) {
			t.Errorf("report %d is %+v, want button %d pressed %v at %+.0f,%+.0f from %d,%d", i, r, button, press, dx, dy, at.x, at.y)
		}
	}
	check(0, got[0], 0, true, 0, 0)
	check(1, got[1], 0, false, 0, 0)
	check(2, got[2], 2, true, 120, 60)
	check(3, got[3], 2, false, 120, 60)
	check(4, got[4], 1, true, 0, 0)
	check(5, got[5], 1, false, 0, 0)
	check(6, got[6], 0, true, 0, 0)
	drags := 0
	for _, r := range got[7:] {
		if r.button != 32 {
			break
		}
		drags++
	}
	if drags < 5 {
		t.Errorf("a drag over 150 pixels reported %d moves, want 10: %+v", drags, got)
	}
	rest := got[7+drags:]
	if len(rest) != 5 {
		t.Fatalf("after the drag foot reported %+v, want a release and 4 wheel turns", rest)
	}
	check(7+drags, rest[0], 0, false, 150, 0)
	for i, b := range []int{64, 65, 67, 66} { // up, down, right, left
		if rest[i+1].button != b {
			t.Errorf("wheel turn %d reported button %d, want %d", i, rest[i+1].button, b)
		}
	}
}

func TestLinuxSelectAndScroll(t *testing.T) {
	s := linux(t)
	_, stream := s.serve(t)
	c := s.connect(t, stream, s.before)
	defer c.Close()
	primary := wl(t, "", "wl-paste", "--primary", "--no-newline")
	t.Cleanup(func() { wl(t, primary, "wl-copy", "--primary") })

	w := s.foot(t, c, "select", "stty -echo\nfor i in $(seq 300); do echo \"line $i\"; done\nexec cat > /dev/null\n")
	x, y, _, h := w.center()
	selected := func(want string) string {
		t.Helper()
		var got string
		waitFor(t, want, func() bool {
			got = strings.TrimSpace(wl(t, "", "wl-paste", "--primary", "--no-newline"))
			return got != ""
		})
		return got
	}
	lineAt := func() int {
		t.Helper()
		wl(t, "", "wl-copy", "--primary", "--clear")
		w.click(x, y, client.ButtonLeft, 3)
		line := selected("a triple click's line")
		n, err := strconv.Atoi(strings.TrimPrefix(line, "line "))
		if err != nil {
			t.Fatalf("a triple click selected %q, want a line", line)
		}
		return n
	}
	w.pointer(x, y, 0)
	at := lineAt()
	if at < 250 {
		t.Fatalf("the window's middle is line %d, want one near the end", at)
	}

	wl(t, "", "wl-copy", "--primary", "--clear")
	w.click(x, y, client.ButtonLeft, 2)
	if got := selected("a double click's word"); got != "line" && got != strconv.Itoa(at) {
		t.Errorf("a double click selected %q, want a word of line %d", got, at)
	}

	wl(t, "", "wl-copy", "--primary", "--clear")
	w.pointer(x, y-h/4, client.ButtonLeft)
	for i := 1; i <= 10; i++ {
		w.pointer(x, y-h/4+i*h/20, client.ButtonLeft)
	}
	w.pointer(x, y+h/4, 0)
	time.Sleep(300 * time.Millisecond)
	if got := selected("a drag's lines"); strings.Count(got, "\n") < 3 {
		t.Errorf("a drag over half the window selected %q, want lines", got)
	}

	w.pointer(x, y, 0)
	w.wheel(0, 120, 10)
	up := lineAt()
	if up >= at {
		t.Errorf("after scrolling up the middle is line %d, want one above %d", up, at)
	}
	w.wheel(0, -120, 10)
	if down := lineAt(); down <= up {
		t.Errorf("after scrolling down the middle is line %d, want one below %d", down, up)
	}
	t.Logf("10 notches scroll %d lines", at-up)
}

// swatch is the color a foot window fills itself with, which the picture
// must show.
var swatch = color.RGBA{200, 40, 120, 255}

// fill is a script that fills foot's window with the swatch.
var fill = fmt.Sprintf("printf '\\033[48;2;%d;%d;%dm'\nfor i in $(seq 60); do printf '%%120s\\n' X; done\nexec sleep 600\n", swatch.R, swatch.G, swatch.B)

func nearSwatch(c color.RGBA) bool {
	d := func(x, y uint8) int { return max(int(x)-int(y), int(y)-int(x)) }
	return d(c.R, swatch.R) <= 8 && d(c.G, swatch.G) <= 8 && d(c.B, swatch.B) <= 8
}

// TestLinuxStreamAndCursor streams the desktop to a client that decodes
// it, with the cursor's position and shape apart, and goes on through a
// change of the output's mode.
func TestLinuxStreamAndCursor(t *testing.T) {
	s := linux(t)
	cmd, stream := childEnv(t, "XDG_STATE_HOME="+s.home, childReal+"=1")
	p := &streamPresenter{}
	c, err := client.Connect(stream, client.Config{
		Decoders: realDecoders{}, Presenter: p,
		Width: s.before.Width, Height: s.before.Height, Scale: s.before.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := s.foot(t, c, "swatch", fill)
	x, y, _, _ := w.center()
	p.mu.Lock()
	p.sample = image.Pt(x, y)
	p.mu.Unlock()

	// The pointer goes beside the sampled pixel, as a compositor drawing
	// software cursors has it in the picture.
	px, py := x+100, y+80
	w.pointer(px, py, 0)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		p.mu.Lock()
		cx, cy, visible, shaped := p.posX, p.posY, p.posVis, p.shape != nil
		p.mu.Unlock()
		if cx == px && cy == py && visible && shaped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the cursor's shape and position at (%d,%d); it was last at (%d,%d) visible %v, shape %v", px, py, cx, cy, visible, shaped)
		}
	}
	// A still screen sends no more pictures, so the last may be from before
	// the pointer moved.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		p.mu.Lock()
		sampled := p.sampled
		p.mu.Unlock()
		if nearSwatch(sampled) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the window's middle decodes as %v, want about %v", sampled, swatch)
		}
	}
	p.mu.Lock()
	pw, ph, sh, sampled := p.lastW, p.lastH, *p.shape, p.sampled
	p.mu.Unlock()
	if pw != s.before.Width&^1 || ph != s.before.Height&^1 {
		t.Errorf("the picture is %dx%d, want %dx%d", pw, ph, s.before.Width&^1, s.before.Height&^1)
	}
	if sh.Width <= 0 || sh.Height <= 0 || len(sh.Pixels) != sh.Width*sh.Height*4 {
		t.Errorf("the cursor's shape is %dx%d in %d bytes", sh.Width, sh.Height, len(sh.Pixels))
	}
	shows := 0
	for i := 3; i < len(sh.Pixels); i += 4 {
		if sh.Pixels[i] != 0 {
			shows++
		}
	}
	t.Logf("picture %dx%d, swatch %v; cursor %dx%d hot (%d,%d), %d pixels showing, at (%d,%d)",
		pw, ph, sampled, sh.Width, sh.Height, sh.HotX, sh.HotY, shows, px, py)

	c.Resize(viewMode.Width, viewMode.Height, viewMode.Scale)
	waitFor(t, "the output to change its mode", func() bool { return s.mode(t) != s.before })
	m := s.mode(t)
	waitFor(t, fmt.Sprintf("a picture of the new mode, %dx%d", m.Width, m.Height), func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.lastW == m.Width&^1 && p.lastH == m.Height&^1
	})
	t.Logf("the session went on at %dx%d", m.Width, m.Height)
	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.restored(t)
}

// viewMode is a view the output changes its mode for.
var viewMode = display.Mode{Width: 1920, Height: 1080, Scale: 1}

// TestLinuxStream60FPS streams a terminal redrawing every frame over
// loopback TCP and times each frame from its capture to the send queue.
func TestLinuxStream60FPS(t *testing.T) {
	s := linux(t)
	cur, err := cursor.New()
	cap, err2 := capture.New(err != nil)
	if err2 != nil {
		t.Fatal(err2)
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
		Width: s.before.Width, Height: s.before.Height, Scale: s.before.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.foot(t, c, "ticker", "stty -echo\nwhile :; do printf '\\r%s %s' $(date +%N) $(date +%N); done\n")
	waitFor(t, "pictures", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.frames > 10
	})

	p.mu.Lock()
	start := p.frames
	p.mu.Unlock()
	timed.mu.Lock()
	timed.samples, timed.waitSum, timed.encodeSum = nil, 0, 0
	timed.mu.Unlock()
	begun := time.Now()
	time.Sleep(5 * time.Second)
	elapsed := time.Since(begun)
	p.mu.Lock()
	frames, w, h := p.frames-start, p.lastW, p.lastH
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
		w, h, frames, ms(elapsed), fps,
		ms(sum/time.Duration(len(samples))), ms(wait), ms(enc),
		ms(samples[len(samples)/2]), ms(samples[len(samples)*95/100]), ms(samples[len(samples)-1]), len(samples))
	if fps < 55 {
		t.Errorf("%.1f fps decoded, want about 60", fps)
	}
}
