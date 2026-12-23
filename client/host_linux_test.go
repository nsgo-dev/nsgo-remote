//go:build linux && !android

package client

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/host"
	sysclip "github.com/nsgo-dev/nsgo-remote/internal/clipboard"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// TestLinuxHostClipboard runs a host on this Wayland session's clipboard,
// with no picture, and client sessions over pipes, copying text, an image
// and files both ways and through wl-clipboard as the session's other
// programs do. Run it in a wlroots session such as Hyprland's with
// NSGO_REMOTE_LINUX set; it puts back the clipboard's content.
func TestLinuxHostClipboard(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_LINUX") == "" {
		t.Skip("set NSGO_REMOTE_LINUX to use this session's clipboard")
	}
	cb, err := sysclip.New()
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := cb.Read()
	defer func() {
		if saved.Text != "" || saved.PNG != nil || saved.Files != nil {
			cb.Write(saved)
		}
	}()
	cb.Write(server.ClipboardContent{Text: "from the Linux host"})

	h := &host.Host{Platform: func() (server.Config, host.DisplayBackend, error) {
		return server.Config{
			Capturer: idleCapturer{}, Encoders: h264Encoders{}, Injector: nopInjector{}, Display: nopDisplay{},
			Clipboard: cb,
		}, nil, nil
	}}
	defer h.Stop()
	connect := func(mode ClipboardMode) *Session {
		a, b := net.Pipe()
		go h.Serve(context.Background(), b, "test")
		s, err := Connect(a, Config{Decoders: h264Decoders{}, Width: 100, Height: 100, Scale: 1, Clipboard: mode})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	take := func(s *Session, what string, ok func(clipboardContent) bool) clipboardContent {
		t.Helper()
		var got clipboardContent
		eventually(t, what, func() bool {
			c, in := s.inbox.take()
			if in {
				got = c
			}
			return in && ok(c)
		})
		return got
	}
	s := connect(ClipboardBoth)
	take(s, "the host's text", func(c clipboardContent) bool { return c.Text == "from the Linux host" })

	s.clipboardChanged(clipboardContent{Text: "from the client ✓"}, false)
	eventually(t, "the host's clipboard to change", func() bool {
		c, _ := cb.Read()
		return c.Text == "from the client ✓"
	})
	png := []byte("\x89PNG\r\n\x1a\nfrom the client")
	s.clipboardChanged(clipboardContent{Text: "client image", PNG: png}, false)
	eventually(t, "the client's image", func() bool {
		c, _ := cb.Read()
		return bytes.Equal(c.PNG, png)
	})

	// Files copied on the host arrive on the client.
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "copied.txt"), []byte("copied"), 0o644)
	cb.Write(server.ClipboardContent{Files: []string{filepath.Join(src, "copied.txt")}})
	got := take(s, "the host's files", func(c clipboardContent) bool { return len(c.Files) == 1 })
	if b, _ := os.ReadFile(got.Files[0]); string(b) != "copied" {
		t.Errorf("the copied file holds %q", b)
	}

	// The session's other programs paste the client's copies and copy to
	// it, an image included.
	if _, err := exec.LookPath("wl-copy"); err == nil {
		s.clipboardChanged(clipboardContent{Text: "pasted by wl-paste"}, false)
		eventually(t, "wl-paste to paste", func() bool {
			out, _ := exec.Command("wl-paste", "-n").Output()
			return string(out) == "pasted by wl-paste"
		})
		cp := exec.Command("wl-copy", "--type", "image/png")
		cp.Stdin = bytes.NewReader(png[:len(png)-6])
		if err := cp.Run(); err != nil {
			t.Fatal(err)
		}
		take(s, "wl-copy's image", func(c clipboardContent) bool { return bytes.Equal(c.PNG, png[:len(png)-6]) })
	} else {
		t.Log("no wl-clipboard to check with")
	}
	s.Close()

	// A client keeping its clipboard to the server takes none of the
	// host's copies.
	s = connect(ClipboardClientToServer)
	defer s.Close()
	s.clipboardChanged(clipboardContent{Text: "one way"}, false)
	eventually(t, "the host's clipboard to change", func() bool {
		c, _ := cb.Read()
		return c.Text == "one way"
	})
	cb.Write(server.ClipboardContent{Text: "kept on the host"})
	time.Sleep(time.Second)
	if c, ok := s.inbox.take(); ok {
		t.Errorf("a one-way client took %+v", c)
	}
}
