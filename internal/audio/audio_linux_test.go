//go:build linux && !android

package audio

import (
	"os"
	"os/exec"
	"testing"
)

// TestLinuxCapture captures the default output's monitor through PipeWire
// while pw-play plays a quiet tone.
func TestLinuxCapture(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_LINUX") == "" && os.Getenv("NSGO_REMOTE_PORTAL") == "" {
		t.Skip("set NSGO_REMOTE_LINUX=1 or NSGO_REMOTE_PORTAL=1 to capture this desktop's sound")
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
	hear(t, c, func() {
		if out, err := exec.Command("pw-play", tone).CombinedOutput(); err != nil {
			t.Logf("pw-play: %v: %s", err, out)
		}
	})
}
