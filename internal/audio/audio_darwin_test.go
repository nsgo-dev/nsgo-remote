//go:build darwin && !ios

package audio

import (
	"os"
	"os/exec"
	"testing"
)

// TestMacOSCapture captures the system's sound while afplay plays a quiet
// tone.
func TestMacOSCapture(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_MACOS") == "" {
		t.Skip("set NSGO_REMOTE_MACOS=1 to capture this Mac's sound")
	}
	src, err := New()
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tone := writeTone(t)
	hear(t, c, func() { exec.Command("afplay", tone).Run() })
}
