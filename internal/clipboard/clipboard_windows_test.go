//go:build windows

package clipboard

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// TestWindowsClipboard writes and reads this desktop's clipboard, putting
// back what it held. Run it in the desktop's session with
// NSGO_REMOTE_WINDOWS set.
func TestWindowsClipboard(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_WINDOWS") == "" {
		t.Skip("set NSGO_REMOTE_WINDOWS to use this desktop's clipboard")
	}
	cb, err := New()
	if err != nil {
		t.Fatal(err)
	}
	start, ok := cb.ChangeCount()
	if !ok {
		t.Fatal("the clipboard is unavailable on the Default desktop")
	}
	saved, err := cb.Read()
	if err != nil {
		t.Fatal(err)
	}
	defer cb.Write(saved)

	text := server.ClipboardContent{Text: "héllo 世界 🎉\nline two"}
	if err := cb.Write(text); err != nil {
		t.Fatal(err)
	}
	if n, _ := cb.ChangeCount(); n == start {
		t.Error("writing left the change count")
	}
	if got, err := cb.Read(); err != nil || got.Text != text.Text || got.PNG != nil || got.Files != nil {
		t.Errorf("read %+v, %v", got, err)
	}

	img := image.NewNRGBA(image.Rect(0, 0, 4, 3))
	img.Set(1, 1, color.NRGBA{10, 20, 30, 255})
	var b bytes.Buffer
	png.Encode(&b, img)
	if err := cb.Write(server.ClipboardContent{Text: "with image", PNG: b.Bytes()}); err != nil {
		t.Fatal(err)
	}
	got, err := cb.Read()
	if err != nil || got.Text != "with image" || !bytes.Equal(got.PNG, b.Bytes()) {
		t.Errorf("read text %q and %d PNG bytes, %v", got.Text, len(got.PNG), err)
	}
	if !available(cfDIB) {
		t.Error("no bitmap beside the PNG")
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "a file.txt")
	os.WriteFile(file, []byte("x"), 0o644)
	sub := filepath.Join(dir, "文件夹")
	os.Mkdir(sub, 0o755)
	if err := cb.Write(server.ClipboardContent{Files: []string{file, sub}}); err != nil {
		t.Fatal(err)
	}
	if got, err := cb.Read(); err != nil || !slices.Equal(got.Files, []string{file, sub}) {
		t.Errorf("read files %q, %v", got.Files, err)
	}
}

// TestWindowsPaste checks that a paste hides its text from the session,
// keeps a write it makes meanwhile for the restore, and puts that back
// once the pastes stop. Run it in the desktop's session with
// NSGO_REMOTE_WINDOWS set.
func TestWindowsPaste(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_WINDOWS") == "" {
		t.Skip("set NSGO_REMOTE_WINDOWS to use this desktop's clipboard")
	}
	cb, err := New()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := cb.Read()
	if err != nil {
		t.Fatal(err)
	}
	defer cb.Write(saved)
	if err := cb.Write(server.ClipboardContent{Text: "before the paste"}); err != nil {
		t.Fatal(err)
	}
	// The session writes what the client copied from its own goroutine.
	client := server.ClipboardContent{Text: "from the client meanwhile"}
	wrote := make(chan error, 1)
	err = Paste("pasted", func() {
		if _, ok := cb.ChangeCount(); ok {
			t.Error("the session sees the clipboard during a paste")
		}
		go func() { wrote <- cb.Write(client) }()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-wrote; err != nil {
		t.Fatalf("a write during the paste: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, ok := cb.ChangeCount()
		got, err := cb.Read()
		if ok && err == nil && got.Text == client.Text {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the clipboard holds %q, %v, want the client's write back", got.Text, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
