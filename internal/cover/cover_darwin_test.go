//go:build darwin && !ios

package cover

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

// The main goroutine keeps the main thread, which runs AppKit's event loop for
// the test that shows a window.
func init() { runtime.LockOSThread() }

func TestMain(m *testing.M) {
	if os.Getenv("NSGO_REMOTE_MACOS") == "" {
		os.Exit(m.Run())
	}
	go func() {
		for !macos.EventLoopRunning() {
			time.Sleep(10 * time.Millisecond)
		}
		if os.Getenv(stuckEnv) != "" {
			stuckCover()
		}
		if os.Getenv(otherEnv) != "" {
			otherCover()
		}
		if os.Getenv(brightEnv) != "" {
			brightness()
		}
		os.Exit(m.Run())
	}()
	macos.RunEventLoop()
}

const (
	stuckEnv  = "NSGO_REMOTE_STUCK_COVER"
	otherEnv  = "NSGO_REMOTE_OTHER_COVER"
	brightEnv = "NSGO_REMOTE_BRIGHTNESS"
)

// smallArea is a corner of the main display, for a cover that leaves the rest
// alone.
func smallArea() *screen {
	const width, height = 200, 120
	id := macos.CGMainDisplayID()
	return &screen{id: id, x: macos.CGDisplayBounds(id).Size.Width - width, width: width, height: height}
}

// stuckCover shows a small cover, has the main thread stop answering and hides
// it, which ends the process with status 7.
func stuckCover() {
	stuckAfter = 300 * time.Millisecond
	if err := macos.Load(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	c := &Cover{desk: &mac{area: smallArea()}, text: English}
	c.OnStuck(func() { macos.ExitNow(7) })
	hide, err := c.Show(context.Background(), func(error) {})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	go func() { _ = macos.OnMain(func() { time.Sleep(time.Minute) }) }()
	time.Sleep(50 * time.Millisecond)
	if !cgEventTapIsEnabled(tapPort.Load()) {
		fmt.Fprintln(os.Stderr, "the lift key is not watched while the main thread is stuck")
		os.Exit(1)
	}
	hide()
	time.Sleep(5 * time.Second) // OnStuck ends the process, just after hide returned
	os.Exit(0)
}

// TestMacOSStuckCover shows on this Mac that a cover goes with its process
// when the main thread no longer answers: a small one, for under a second.
func TestMacOSStuckCover(t *testing.T) {
	mayCapture(t)
	cmd := exec.CommandContext(t.Context(), os.Args[0])
	cmd.Env = append(os.Environ(), stuckEnv+"=1")
	start := time.Now()
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("the process with the stuck cover ended with %v: %s", err, out)
	}
	t.Logf("the process ended after %v", time.Since(start).Round(time.Millisecond))
}

// otherCover shows a small cover until its standard input ends.
func otherCover() {
	if err := macos.Load(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	c := &Cover{desk: &mac{area: smallArea()}, text: English}
	hide, err := c.Show(context.Background(), func(error) {})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("up")
	_, _ = io.Copy(io.Discard, os.Stdin)
	hide()
	os.Exit(0)
}

// brightness prints the mean, of 255, of what a new capture shows where a small
// cover is, away from its text and mark.
func brightness() {
	if err := macos.Load(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	area := smallArea()
	const side = 16
	var px []byte
	var err error
	// The first captures of a process may send no picture while others of its
	// program live (#119).
	for range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		px, _, err = capture.Patch(ctx, area.id, area.x+area.width-side-6, macos.CGDisplayBounds(area.id).Size.Height-area.height+6, side)
		cancel()
		if err == nil {
			break
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sum := 0
	for i := 0; i < len(px); i += 4 {
		sum += int(px[i]) + int(px[i+1]) + int(px[i+2])
	}
	fmt.Println(float64(sum) / float64(len(px)/4*3))
	os.Exit(0)
}

// watched is a corner of a running capture.
type watched struct {
	t *testing.T
	// luma is its mean, away from text and mark. Black is 16.
	luma atomic.Int64
}

// watchArea captures the main display until the test ends, and keeps an eye on
// area.
func watchArea(t *testing.T, ctx context.Context, area *screen) *watched {
	t.Helper()
	c, err := capture.New()
	if err != nil {
		t.Fatal(err)
	}
	w := &watched{t: t}
	bounds := macos.CGDisplayBounds(macos.CGMainDisplayID()).Size
	ctx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			got, err := c.Next(ctx)
			if err != nil {
				return
			}
			f := got.(*capture.Frame)
			scale := float64(f.Width) / bounds.Width
			sum, n := 0, 0
			for y := int((bounds.Height - area.height + 6) * scale); y < int((bounds.Height-area.height+26)*scale); y++ {
				for x := int((bounds.Width - area.width + 6) * scale); x < int((bounds.Width-6)*scale); x++ {
					sum += int(f.Data[y*f.Stride+x])
					n++
				}
			}
			f.Done()
			w.luma.Store(int64(sum / n))
		}
	}()
	t.Cleanup(func() { cancel(); <-stopped })
	return w
}

func (w *watched) wait(what string, ok func(luma int64) bool) {
	w.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(w.luma.Load()); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("the capture does not show %s: luma %d", what, w.luma.Load())
		}
	}
}

// mayCapture skips a test that needs to show a window and capture it, and
// never asks for the permission.
func mayCapture(t *testing.T) {
	t.Helper()
	if os.Getenv("NSGO_REMOTE_MACOS") == "" {
		t.Skip("set NSGO_REMOTE_MACOS=1 to show a small window on this Mac")
	}
	if err := macos.Load(); err != nil {
		t.Fatal(err)
	}
	var allowed func() bool
	if err := macos.Bind(macos.CoreGraphics, map[string]any{"CGPreflightScreenCaptureAccess": &allowed}, nil); err != nil {
		t.Fatal(err)
	}
	if !allowed() || macos.ScreenLocked() {
		t.Skip("this process may not capture the screen, or the screen is locked")
	}
}

func TestMarked(t *testing.T) {
	px := make([]byte, markSide*markSide*4)
	for y := range markSide {
		for x := range markSide {
			c := markColor(x/markCell, y/markCell)
			copy(px[(y*markSide+x)*4:], []byte{c[2], c[1], c[0], 255})
		}
	}
	if !marked(px, markSide) {
		t.Error("the mark itself is not recognized")
	}
	for i := range px {
		px[i] = 0
	}
	if marked(px, markSide) {
		t.Error("black passes for the mark")
	}
}

// TestMacOSSmallCover proves on this Mac that captures, running and new, leave
// the cover out: a small one in a corner, for about a second, not over the
// displays. It never asks for the permission to capture.
func TestMacOSSmallCover(t *testing.T) {
	mayCapture(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	m := &mac{area: smallArea()}
	if err := m.ready(); err != nil {
		t.Fatal(err)
	}

	running := watchArea(t, ctx, m.area)
	wait := running.wait
	wait("anything", func(l int64) bool { return l > 0 })
	before := running.luma.Load()

	// Each window is there for a second or so, and but for the last shows only
	// its mark.
	with := func(what string, f func(p panel)) {
		t.Helper()
		p, err := m.open(*m.area)
		if err != nil {
			t.Fatal(err)
		}
		shown := time.Now()
		defer func() {
			p.close()
			t.Logf("%s: the window was up for %v", what, time.Since(shown).Round(time.Millisecond))
			_ = m.exclude(context.Background(), nil)
		}()
		f(p)
	}
	with("not left out", func(p panel) {
		// A busy Mac takes its time to draw the window.
		for end := time.Now().Add(5 * time.Second); ; {
			time.Sleep(settle)
			seen, err := p.seen(ctx)
			if err == nil && seen {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("a capture shows the mark: %v, %v", seen, err)
			}
		}
	})
	with("left out", func(p panel) {
		if err := m.exclude(ctx, []panel{p}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(settle)
		if seen, err := p.seen(ctx); err != nil || seen {
			t.Fatalf("a capture shows the mark: %v, %v", seen, err)
		}
	})
	if before < 24 {
		t.Skipf("the screen is black there already (luma %d): nothing to tell a running capture by", before)
	}
	with("left out of the running capture", func(p panel) {
		p.darken(Text{})
		wait("the cover it does not leave out", func(l int64) bool { return l < 20 })
		if err := m.exclude(ctx, []panel{p}); err != nil {
			t.Fatal(err)
		}
		wait("what is beneath the cover", func(l int64) bool { return l > before-8 && l < before+8 })
	})
}

// TestMacOSCoverOfAnotherProcess shows on this Mac that captures, running and
// new, leave out the cover another process shows: a small one, for some seconds. It comes last, since macOS may send this process no
// picture afterwards (#119).
func TestMacOSCoverOfAnotherProcess(t *testing.T) {
	mayCapture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	watch := watchArea(t, ctx, smallArea())
	watch.wait("anything", func(l int64) bool { return l > 0 })
	before := watch.luma.Load()
	if before < 24 {
		t.Skipf("the screen is black there already (luma %d)", before)
	}
	// What is beneath may change meanwhile, but the cover is under 20, as
	// TestMacOSSmallCover shows.
	notBlack := func(l int64) bool { return l >= 24 }

	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(), otherEnv+"=1")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("the process with the cover: %v", err)
		}
	}()
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "up\n" {
		t.Fatalf("the other process showed no cover: %q, %v", line, err)
	}
	time.Sleep(700 * time.Millisecond) // one look at the windows, and the next picture
	watch.wait("what is beneath the cover", notBlack)
	// A session that begins now has a process of its own.
	fresh := exec.CommandContext(ctx, os.Args[0])
	fresh.Env = append(os.Environ(), brightEnv+"=1")
	fresh.Stderr = os.Stderr
	var bright float64
	if seen, err := fresh.Output(); err != nil {
		t.Logf("a new process got no picture at all (#119), so it proves nothing: %v", err)
	} else if _, err := fmt.Sscan(string(seen), &bright); err != nil || bright < 8 {
		t.Errorf("a new process captures the cover: brightness %q", seen)
	}
	t.Logf("luma %d before the cover and %d with it, and a new process sees a brightness of %.0f", before, watch.luma.Load(), bright)
}
