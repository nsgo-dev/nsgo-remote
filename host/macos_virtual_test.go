//go:build darwin && !ios

package host

import (
	"fmt"
	"testing"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
)

// The views have sizes no Mac display's mode has: one at a scale of 1, one
// HiDPI.
var (
	viewOdd       = display.Mode{Width: 1334, Height: 876, Scale: 1}
	viewOddScaled = display.Mode{Width: 2668, Height: 1752, Scale: 2}
)

type hevcDecoders struct{ realDecoders }

func (hevcDecoders) Codecs() []string { return []string{codec.HEVC, codec.H264} }

// virtual returns the virtual display standing in for the main one: the
// main display, listed alone while it mirrors one of NSGo Remote's.
func (s *system) virtual(t *testing.T) (display.Info, bool) {
	t.Helper()
	list, err := display.List()
	if err != nil {
		t.Fatal(err)
	}
	if display.Find(list, s.id) >= 0 {
		return display.Info{}, false
	}
	for _, d := range list {
		if d.Name == "NSGo Remote" && d.Primary {
			return d, true
		}
	}
	return display.Info{}, false
}

// virtualGone waits until the main display is back as it was, and the
// journal is deleted.
func (s *system) virtualGone(t *testing.T) {
	t.Helper()
	waitFor(t, "the virtual display to go", func() bool {
		_, ok := s.virtual(t)
		list, err := display.List()
		return !ok && err == nil && len(list) > 0 && list[0].ID == s.id && s.mode(t) == s.before && !exists(s.journal)
	})
}

// TestMacOSVirtual streams views no mode fits through a virtual display of
// their size, which the main display mirrors and the pointer moves on, and
// which goes as the session ends.
func TestMacOSVirtual(t *testing.T) {
	s := macOS(t)
	cmd, stream := childEnv(t, "HOME="+s.home, childReal+"=1")
	p := &streamPresenter{}
	// HEVC too, as the app takes it: H.264 encodes no picture of a 5K
	// display, which streams until the virtual display stands in.
	c, err := client.Connect(stream, client.Config{
		Decoders: hevcDecoders{}, Presenter: p,
		Width: viewOdd.Width, Height: viewOdd.Height, Scale: viewOdd.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	pictured := func(v display.Mode) {
		t.Helper()
		waitFor(t, fmt.Sprintf("a %dx%d virtual display and picture", v.Width, v.Height), func() bool {
			d, ok := s.virtual(t)
			p.mu.Lock()
			defer p.mu.Unlock()
			return ok && d.Width == v.Width && d.Height == v.Height && d.Scale == v.Scale &&
				p.lastW == v.Width && p.lastH == v.Height
		})
	}
	pictured(viewOdd)
	if _, v := readJournal(t, s.journal); v[s.id] == "" {
		t.Errorf("journal %v, want the virtual display", v)
	}
	at := func(x, y int) {
		t.Helper()
		c.Pointer(x, y, 0)
		waitFor(t, fmt.Sprintf("the cursor at %d,%d of the picture", x, y), func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.posSeen && p.posX == x && p.posY == y
		})
	}
	at(400, 300)

	c.Resize(viewOddScaled.Width, viewOddScaled.Height, viewOddScaled.Scale)
	pictured(viewOddScaled)
	at(800, 600)
	d, _ := s.virtual(t)
	t.Logf("the virtual display %+v", d)
	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.virtualGone(t)
}

// TestMacOSVirtualAfterKill kills the server while a virtual display
// stands in: macOS removes it with the process, and the next server
// deletes the journal.
func TestMacOSVirtualAfterKill(t *testing.T) {
	s := macOS(t)
	cmd, stream := childEnv(t, "HOME="+s.home, childReal+"=1")
	s.connect(t, stream, viewOdd)
	waitFor(t, "a journaled virtual display", func() bool {
		_, ok := s.virtual(t)
		_, v := readJournal(t, s.journal)
		return ok && v[s.id] != ""
	})
	cmd.Process.Kill()
	cmd.Wait()
	waitFor(t, "macOS to remove the virtual display", func() bool {
		_, ok := s.virtual(t)
		return !ok && s.mode(t) == s.before
	})
	if !exists(s.journal) {
		t.Fatal("the killed server left no journal")
	}
	_, stream = childEnv(t, "HOME="+s.home, childReal+"=1")
	defer stream.Close()
	s.virtualGone(t)
}
