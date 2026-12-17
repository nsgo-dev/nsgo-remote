//go:build linux && !android

package host

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oneo-me/nsgo-remote/client"
	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/internal/inject"
	"github.com/oneo-me/nsgo-remote/server"
)

// portalTest runs the tests that serve this GNOME or KDE session through
// its desktop portal: they type into foot, move the pointer and change the
// monitor's mode. The first session asks the user to share the desktop and
// allow remote interaction; the restore token kept in a state directory of
// the tests' own spares them asking again.
const portalTest = "NSGO_REMOTE_PORTAL"

func portalDesktop(t *testing.T) *system {
	if os.Getenv(portalTest) == "" {
		t.Skipf("set %s=1 to type, click and change display modes on this GNOME or KDE session", portalTest)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, ".local", "state", "nsgo-remote-test")
	t.Setenv("XDG_STATE_HOME", state)
	modes, err := display.NewMutter()
	if err != nil {
		if modes, err = display.NewKScreen(); err != nil {
			t.Fatal(err)
		}
	}
	s := &system{modes: modes, home: state}
	if s.journal, err = display.Path(); err != nil {
		t.Fatal(err)
	}
	// A run that failed may have left its journal.
	if err := display.NewJournal(s.journal, modes).Restore(); err != nil {
		t.Fatal(err)
	}
	s.id, s.before = s.main(t)
	t.Cleanup(func() {
		if _, m := s.main(t); m != s.before {
			t.Errorf("the tests left the monitor at %+v; setting %+v back", m, s.before)
			s.modes.Set(s.id, s.before)
		}
	})
	return s
}

// portalView is a view the monitor changes its mode for.
var portalView = display.Mode{Width: 1024, Height: 768, Scale: 1}

func TestPortalSession(t *testing.T) {
	s := portalDesktop(t)
	cfg, modes, err := backends()
	if err != nil {
		t.Fatal(err)
	}
	if typ := fmt.Sprintf("%T", cfg.Capturer); !strings.Contains(typ, "portal") {
		t.Fatalf("the backends capture through %s, not the portal", typ)
	}
	if cfg.Cursor == nil {
		t.Fatal("the portal sends no cursor apart")
	}
	cfg.Display = display.NewJournal(s.journal, modes)
	srv := server.New(cfg)
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, a) }()
	p := &streamPresenter{}
	c, err := client.Connect(b, client.Config{
		Decoders: realDecoders{}, Presenter: p,
		Width: portalView.Width, Height: portalView.Height, Scale: portalView.Scale,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	slow := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	slow("a picture of the followed mode", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.lastW == portalView.Width && p.lastH == portalView.Height
	})
	if m := s.mode(t); m.Width != portalView.Width || m.Height != portalView.Height || !exists(s.journal) {
		t.Fatalf("the monitor is %+v, journal %v", m, exists(s.journal))
	}

	// foot opens in the middle of the screen; a click there focuses it.
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	script := filepath.Join(dir, "script.sh")
	os.WriteFile(script, []byte(fmt.Sprintf("echo $$ > %s/pid\nstty raw -echo\nexec cat > %s\n", dir, out)), 0o600)
	cmd := exec.Command("foot", "--app-id", "nsgo-remote-test", "--window-size-pixels", "600x400", "sh", script)
	cmd.Env = append(os.Environ(), "WAYLAND_DISPLAY="+cmp(os.Getenv("WAYLAND_DISPLAY"), "wayland-0"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pid, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
			exec.Command("kill", strings.TrimSpace(string(pid))).Run()
		}
		cmd.Wait()
	})
	time.Sleep(2 * time.Second)
	x, y := portalView.Width/2, portalView.Height/2
	c.Pointer(x, y, 0)
	slow("the cursor at the pointer", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.posX == x && p.posY == y && p.posVis && p.shape != nil
	})
	c.Pointer(x, y, client.ButtonLeft)
	c.Pointer(x, y, 0)
	time.Sleep(500 * time.Millisecond)

	c.Text("Hi, you!")
	for _, u := range []inject.Usage{inject.KeyO, inject.KeyK, inject.KeyEnter} {
		c.Key(u, true)
		c.Key(u, false)
	}
	// Shift held when the session ends is released.
	c.Key(inject.KeyLeftShift, true)
	want := "Hi, you!ok\r"
	var got string
	for deadline := time.Now().Add(10 * time.Second); got != want; time.Sleep(20 * time.Millisecond) {
		data, _ := os.ReadFile(out)
		if got = string(data); time.Now().After(deadline) {
			t.Fatalf("foot read %q, want %q", got, want)
		}
	}
	c.Close()
	if err := <-served; err != nil {
		t.Errorf("serve: %v", err)
	}
	slow("the monitor to be restored", func() bool { return s.mode(t) == s.before && !exists(s.journal) })
}

func cmp(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func TestPortalRestoreAfterKill(t *testing.T) {
	s := portalDesktop(t)
	cmd, stream := childEnv(t, "XDG_STATE_HOME="+s.home, childReal+"=1")
	s.connect(t, stream, portalView)
	for deadline := time.Now().Add(30 * time.Second); !exists(s.journal) || s.mode(t).Width != portalView.Width; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the monitor to follow")
		}
	}
	cmd.Process.Kill()
	cmd.Wait()
	if !exists(s.journal) {
		t.Fatal("the killed server left no journal")
	}
	_, stream = childEnv(t, "XDG_STATE_HOME="+s.home, childReal+"=1")
	s.restored(t)
	stream.Close()
}
