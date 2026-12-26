//go:build darwin && !ios

package cover

import (
	"context"
	"errors"
	"fmt"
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
		os.Exit(m.Run())
	}()
	macos.RunEventLoop()
}

const stuckEnv = "NSGO_REMOTE_STUCK_COVER"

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
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	main := macos.CGMainDisplayID()
	bounds := macos.CGDisplayBounds(main)
	m := &mac{area: smallArea()}
	width, height := m.area.width, m.area.height
	if err := m.ready(); err != nil {
		t.Fatal(err)
	}

	running, err := capture.New()
	if err != nil {
		t.Fatal(err)
	}
	// luma is the window's place in the running capture: its mean, away from
	// text and mark. Black is 16.
	var luma atomic.Int64
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			got, err := running.Next(ctx)
			if err != nil {
				return
			}
			f := got.(*capture.Frame)
			scale := float64(f.Width) / bounds.Size.Width
			sum, n := 0, 0
			for y := int((bounds.Size.Height - height + 6) * scale); y < int((bounds.Size.Height-height+26)*scale); y++ {
				for x := int((bounds.Size.Width - width + 6) * scale); x < int((bounds.Size.Width-6)*scale); x++ {
					sum += int(f.Data[y*f.Stride+x])
					n++
				}
			}
			f.Done()
			luma.Store(int64(sum / n))
		}
	}()
	defer func() { cancel(); <-stopped }()
	wait := func(what string, ok func(luma int64) bool) {
		t.Helper()
		for end := time.Now().Add(time.Second); !ok(luma.Load()); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("the running capture does not show %s: luma %d", what, luma.Load())
			}
		}
	}
	wait("anything", func(l int64) bool { return l > 0 })
	before := luma.Load()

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
		time.Sleep(settle)
		if seen, err := p.seen(ctx); err != nil || !seen {
			t.Fatalf("a capture shows the mark: %v, %v", seen, err)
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
