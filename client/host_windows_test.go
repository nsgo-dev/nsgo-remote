//go:build windows

package client

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/host"
	sysclip "github.com/nsgo-dev/nsgo-remote/internal/clipboard"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// TestWindowsHostClipboardAndDrop runs a host on this desktop's clipboard and
// Desktop folder, with no picture, and a client session over a pipe. Run it
// in the desktop's session with NSGO_REMOTE_WINDOWS set; it puts back the
// clipboard and removes the files it drops.
func TestWindowsHostClipboardAndDrop(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_WINDOWS") == "" {
		t.Skip("set NSGO_REMOTE_WINDOWS to use this desktop's clipboard and Desktop")
	}
	cb, err := sysclip.New()
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := cb.Read()
	defer cb.Write(saved)
	cb.Write(server.ClipboardContent{Text: "from the Windows host"})

	h := &host.Host{Platform: func() (server.Config, host.DisplayBackend, error) {
		return server.Config{
			Capturer: idleCapturer{}, Encoders: h264Encoders{}, Injector: nopInjector{}, Display: nopDisplay{},
			Clipboard: cb,
		}, nil, nil
	}}
	a, b := net.Pipe()
	go h.Serve(context.Background(), b, "test")
	defer h.Stop()
	done := make(chan Transfer, 16)
	s, err := Connect(a, Config{Decoders: h264Decoders{}, Width: 100, Height: 100, Scale: 1,
		OnTransfer: func(tr Transfer) {
			if tr.Done {
				done <- tr
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var got clipboardContent
	eventually(t, "the host's clipboard", func() bool {
		c, ok := s.inbox.take()
		got = c
		return ok
	})
	if got.Text != "from the Windows host" {
		t.Errorf("client got %+v", got)
	}
	s.clipboardChanged(clipboardContent{Text: "from the client ✓"}, false)
	eventually(t, "the host's clipboard to change", func() bool {
		c, _ := cb.Read()
		return c.Text == "from the client ✓"
	})

	// Files copied on the host arrive on the client.
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "copied.txt"), []byte("copied"), 0o644)
	cb.Write(server.ClipboardContent{Files: []string{filepath.Join(src, "copied.txt")}})
	eventually(t, "the host's files", func() bool {
		c, ok := s.inbox.take()
		got = c
		return ok && len(c.Files) == 1
	})
	if b, _ := os.ReadFile(got.Files[0]); string(b) != "copied" {
		t.Errorf("the copied file holds %q", b)
	}
	if tr := <-done; !tr.Incoming || !tr.Clipboard || tr.Err != nil {
		t.Errorf("the clipboard transfer ended as %+v", tr)
	}

	// Dropped files go to the Desktop beside what is there.
	home, _ := os.UserHomeDir()
	name := "nsgo-remote-drop-test.txt"
	os.WriteFile(filepath.Join(src, name), []byte("dropped"), 0o644)
	if _, err := s.SendFiles([]string{filepath.Join(src, name), filepath.Join(src, name)}); err != nil {
		t.Fatal(err)
	}
	select {
	case tr := <-done:
		if tr.Err != nil {
			t.Fatalf("the drop failed: %v", tr.Err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the drop never ended")
	}
	var found []string
	for _, desk := range []string{filepath.Join(home, "Desktop"), filepath.Join(home, "OneDrive", "Desktop")} {
		entries, _ := os.ReadDir(desk)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "nsgo-remote-drop-test") {
				found = append(found, e.Name())
				os.Remove(filepath.Join(desk, e.Name()))
			}
		}
	}
	if len(found) != 2 {
		t.Errorf("found %v on the Desktop, want the file and its (2)", found)
	}
	t.Logf("dropped as %v", found)
}
