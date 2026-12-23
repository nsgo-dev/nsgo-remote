//go:build linux && !android

package host

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
)

// workspaces returns the workspace each output shows.
func workspaces(t *testing.T) map[string]int {
	t.Helper()
	var monitors []struct {
		Name            string
		ActiveWorkspace struct{ ID int }
	}
	if err := json.Unmarshal([]byte(hyprctl(t, "monitors", "-j")), &monitors); err != nil {
		t.Fatal(err)
	}
	ws := map[string]int{}
	for _, m := range monitors {
		ws[m.Name] = m.ActiveWorkspace.ID
	}
	return ws
}

// headless returns the headless output standing in for the session's, or
// false without one.
func headless(t *testing.T) (display.Info, bool) {
	t.Helper()
	list, err := display.List()
	if err != nil {
		t.Fatal(err)
	}
	if i := display.Find(list, display.VirtualName); i >= 0 {
		return list[i], true
	}
	return display.Info{}, false
}

// virtualGone waits until the headless output is gone, the session's own
// output shows its workspace again and the journal is deleted.
func (s *system) virtualGone(t *testing.T, ws int) {
	t.Helper()
	waitFor(t, "the headless output to go", func() bool {
		_, ok := headless(t)
		return !ok && workspaces(t)[s.id] == ws && !exists(s.journal)
	})
	if m := s.mode(t); m != s.before {
		t.Errorf("the output is %+v, want %+v", m, s.before)
	}
}

// noLeftover removes a headless output a failed test leaves.
func noLeftover(t *testing.T) {
	t.Cleanup(func() {
		if _, ok := headless(t); ok {
			t.Errorf("the test left %s; removing it", display.VirtualName)
			hyprctl(t, "output", "remove", display.VirtualName)
		}
	})
}

// The views have sizes no mode of a monitor has.
var (
	viewOdd       = display.Mode{Width: 1334, Height: 876, Scale: 1}
	viewOddScaled = display.Mode{Width: 1000, Height: 700, Scale: 2}
)

// TestLinuxVirtual streams a view no mode fits through a headless output
// of its size, which takes the output's workspace and the pointer, follows
// a resize and goes as the session ends.
func TestLinuxVirtual(t *testing.T) {
	s := linux(t)
	noLeftover(t)
	ws := workspaces(t)[s.id]
	cmd, stream := childEnv(t, "XDG_STATE_HOME="+s.home, childReal+"=1")
	p := &streamPresenter{}
	c, err := client.Connect(stream, client.Config{
		Decoders: realDecoders{}, Presenter: p,
		Width: viewOdd.Width, Height: viewOdd.Height, Scale: viewOdd.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	pictured := func(v display.Mode) {
		t.Helper()
		waitFor(t, fmt.Sprintf("a %dx%d headless output and picture", v.Width, v.Height), func() bool {
			h, ok := headless(t)
			p.mu.Lock()
			defer p.mu.Unlock()
			return ok && h.Width == v.Width && h.Height == v.Height && h.Scale == v.Scale &&
				p.lastW == v.Width && p.lastH == v.Height
		})
	}
	pictured(viewOdd)
	if got := workspaces(t); got[display.VirtualName] != ws {
		t.Errorf("workspaces %v: %d is not on the headless output", got, ws)
	}
	if m := s.mode(t); m != s.before {
		t.Errorf("the output changed to %+v under the headless one", m)
	}
	if _, v := readJournal(t, s.journal); v[s.id] != display.VirtualName {
		t.Errorf("journal %v, want the headless output", v)
	}
	h, _ := headless(t)
	c.Pointer(100, 50, 0)
	waitFor(t, "the pointer on the headless output", func() bool {
		var at struct{ X, Y float64 }
		return json.Unmarshal([]byte(hyprctl(t, "cursorpos", "-j")), &at) == nil &&
			math.Abs(at.X-(h.Bounds.X+100)) <= 1 && math.Abs(at.Y-(h.Bounds.Y+50)) <= 1
	})

	c.Resize(viewOddScaled.Width, viewOddScaled.Height, viewOddScaled.Scale)
	pictured(viewOddScaled)
	h, _ = headless(t)
	t.Logf("the headless output %+v", h)
	c.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("serve: %v", err)
	}
	s.virtualGone(t, ws)
}

// TestLinuxVirtualAfterKill kills the server while a headless output
// stands in, which the next server removes as it starts.
func TestLinuxVirtualAfterKill(t *testing.T) {
	s := linux(t)
	noLeftover(t)
	ws := workspaces(t)[s.id]
	cmd, stream := childEnv(t, "XDG_STATE_HOME="+s.home)
	s.connect(t, stream, viewOdd)
	waitFor(t, "a journaled headless output", func() bool {
		_, ok := headless(t)
		_, v := readJournal(t, s.journal)
		return ok && v[s.id] == display.VirtualName
	})
	cmd.Process.Kill()
	cmd.Wait()
	if _, ok := headless(t); !ok {
		t.Fatal("the killed server's headless output went")
	}
	_, stream = childEnv(t, "XDG_STATE_HOME="+s.home)
	defer stream.Close()
	s.virtualGone(t, ws)
}
