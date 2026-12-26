//go:build darwin && !ios

package cover

import (
	"context"
	"os"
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
		os.Exit(m.Run())
	}()
	macos.RunEventLoop()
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
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	main := macos.CGMainDisplayID()
	bounds := macos.CGDisplayBounds(main)
	const width, height = 200, 120
	m := &mac{area: &screen{id: main, x: bounds.Size.Width - width, y: 0, width: width, height: height}}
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
