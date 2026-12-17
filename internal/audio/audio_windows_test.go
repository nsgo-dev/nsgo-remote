package audio

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

// TestWindowsCapture captures the default output's loopback while
// PowerShell plays a quiet tone.
func TestWindowsCapture(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_WINDOWS") == "" {
		t.Skip("set NSGO_REMOTE_WINDOWS=1 to capture this machine's sound")
	}
	src, err := New()
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Open()
	if errors.Is(err, errNotFound) {
		t.Skipf("this machine has no output to capture: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tone := writeTone(t)
	hear(t, c, func() {
		exec.Command("powershell", "-NoProfile", "-Command", "(New-Object Media.SoundPlayer '"+tone+"').PlaySync()").Run()
	})
}
