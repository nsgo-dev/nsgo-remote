//go:build darwin && !ios

package clipboard

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// TestMacOSPasteboard writes and reads the general pasteboard, putting back
// its text, image or files after. Run it with NSGO_REMOTE_MACOS set.
func TestMacOSPasteboard(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_MACOS") == "" {
		t.Skip("set NSGO_REMOTE_MACOS to use this Mac's pasteboard")
	}
	cb, err := New()
	if err != nil {
		t.Fatal(err)
	}
	start, ok := cb.ChangeCount()
	if !ok {
		t.Skip("the screen is locked")
	}
	saved, _ := cb.Read()
	defer cb.Write(saved)

	if err := cb.Write(server.ClipboardContent{Text: "héllo 世界 🎉"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := cb.ChangeCount(); n == start {
		t.Error("writing left the change count")
	}
	if got, _ := cb.Read(); got.Text != "héllo 世界 🎉" || got.PNG != nil || got.Files != nil {
		t.Errorf("read %+v", got)
	}

	var b bytes.Buffer
	png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 3, 2)))
	cb.Write(server.ClipboardContent{Text: "with image", PNG: b.Bytes()})
	if got, _ := cb.Read(); got.Text != "with image" || !bytes.Equal(got.PNG, b.Bytes()) {
		t.Errorf("read text %q and %d PNG bytes", got.Text, len(got.PNG))
	}

	dir, _ := filepath.EvalSymlinks(t.TempDir())
	file := filepath.Join(dir, "a file.txt")
	os.WriteFile(file, []byte("x"), 0o644)
	sub := filepath.Join(dir, "文件夹")
	os.Mkdir(sub, 0o755)
	cb.Write(server.ClipboardContent{Files: []string{file, sub}})
	if got, _ := cb.Read(); !slices.Equal(got.Files, []string{file, sub}) {
		t.Errorf("read files %q", got.Files)
	}
}
