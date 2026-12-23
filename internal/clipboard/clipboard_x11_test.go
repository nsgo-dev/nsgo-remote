//go:build linux && !android

package clipboard

import (
	"bytes"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/x11/x11test"
	"github.com/nsgo-dev/nsgo-remote/server"
)

func x11Clipboard(t *testing.T, s *x11test.Server) *xClipboard {
	t.Helper()
	conn, err := s.Connect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c, err := openX11(conn)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// changed waits for c's change count to pass before.
func changed(t *testing.T, c *xClipboard, before int64) int64 {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if n, ok := c.ChangeCount(); !ok {
			t.Fatal("the clipboard is unavailable")
		} else if n != before {
			return n
		}
	}
	t.Fatal("the change count stayed")
	return 0
}

func TestX11Clipboard(t *testing.T) {
	s := x11test.New(t)
	a, b := x11Clipboard(t, s), x11Clipboard(t, s)
	if c, err := b.Read(); err != nil || c.Text != "" || c.PNG != nil || c.Files != nil {
		t.Fatalf("with no owner, read %+v, %v", c, err)
	}
	count, _ := b.ChangeCount()

	if err := a.Write(server.ClipboardContent{Text: "héllo"}); err != nil {
		t.Fatal(err)
	}
	count = changed(t, b, count)
	if c, err := b.Read(); err != nil || c.Text != "héllo" {
		t.Errorf("read %+v, %v", c, err)
	}
	if c, err := a.Read(); err != nil || c.Text != "héllo" {
		t.Errorf("the owner read %+v, %v", c, err)
	}

	// A picture over a chunk goes by INCR.
	png := make([]byte, 3*maxChunk+123)
	for i := range png {
		png[i] = byte(rand.N(256))
	}
	if err := a.Write(server.ClipboardContent{Text: "pic", PNG: png}); err != nil {
		t.Fatal(err)
	}
	count = changed(t, b, count)
	if c, err := b.Read(); err != nil || c.Text != "pic" || !bytes.Equal(c.PNG, png) {
		t.Errorf("read %q and %d bytes of picture, %v", c.Text, len(c.PNG), err)
	}

	// Files the other end writes take the selection from the first.
	files := []string{"/tmp/a b.txt", "/home/u/dir"}
	if err := b.Write(server.ClipboardContent{Files: files}); err != nil {
		t.Fatal(err)
	}
	changed(t, a, count)
	if c, err := a.Read(); err != nil || !slices.Equal(c.Files, files) {
		t.Errorf("read %+v, %v", c, err)
	}
	a.mu.Lock()
	own := a.own
	a.mu.Unlock()
	if own != nil {
		t.Error("the first end still owns the selection")
	}
}

// TestX11ClipboardDisplay keeps two ends' clipboards in step through the
// X11 display DISPLAY names, and with xclip where it is installed.
func TestX11ClipboardDisplay(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_X11") == "" || os.Getenv("DISPLAY") == "" {
		t.Skip("set NSGO_REMOTE_X11=1 and DISPLAY to use an X11 display's clipboard")
	}
	open := func() *xClipboard {
		c, err := NewX11()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.(*xClipboard).conn.Close() })
		return c.(*xClipboard)
	}
	a, b := open(), open()
	count, _ := b.ChangeCount()
	if err := a.Write(server.ClipboardContent{Text: "héllo X11"}); err != nil {
		t.Fatal(err)
	}
	count = changed(t, b, count)
	if c, err := b.Read(); err != nil || c.Text != "héllo X11" {
		t.Errorf("read %+v, %v", c, err)
	}
	png := make([]byte, 5*maxChunk/2)
	for i := range png {
		png[i] = byte(rand.N(256))
	}
	if err := a.Write(server.ClipboardContent{PNG: png}); err != nil {
		t.Fatal(err)
	}
	count = changed(t, b, count)
	if c, err := b.Read(); err != nil || !bytes.Equal(c.PNG, png) {
		t.Errorf("read %d bytes of picture, %v", len(c.PNG), err)
	}
	files := []string{"/tmp/x y.txt"}
	if err := b.Write(server.ClipboardContent{Files: files}); err != nil {
		t.Fatal(err)
	}
	changed(t, a, count)
	if c, err := a.Read(); err != nil || !slices.Equal(c.Files, files) {
		t.Errorf("read %+v, %v", c, err)
	}

	xclip, err := exec.LookPath("xclip")
	if err != nil {
		t.Log("xclip is not installed; skipping another client's clipboard")
		return
	}
	if err := a.Write(server.ClipboardContent{Text: "to xclip ✓"}); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(xclip, "-selection", "clipboard", "-o").Output()
	if err != nil || string(out) != "to xclip ✓" {
		t.Errorf("xclip read %q, %v", out, err)
	}
	count, _ = a.ChangeCount()
	cmd := exec.Command(xclip, "-selection", "clipboard", "-i")
	cmd.Stdin = strings.NewReader("from xclip ✓")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	changed(t, a, count)
	if c, err := a.Read(); err != nil || c.Text != "from xclip ✓" {
		t.Errorf("read %+v from xclip, %v", c, err)
	}
}
