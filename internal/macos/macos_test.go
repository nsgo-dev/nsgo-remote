//go:build darwin

package macos

import "testing"

func TestWakeDisplay(t *testing.T) {
	if err := WakeDisplay(); err != nil {
		t.Fatalf("first WakeDisplay: %v", err)
	}
	wakeMu.Lock()
	firstID := wakeAssertionID
	wakeMu.Unlock()
	if firstID == 0 {
		t.Error("WakeDisplay left wakeAssertionID == 0")
	}
	// Calling again reuses the assertion ID cleanly without error.
	if err := WakeDisplay(); err != nil {
		t.Fatalf("second WakeDisplay: %v", err)
	}
}

func TestScreenLocked(t *testing.T) {
	// Must execute cleanly on macOS without error or panic.
	locked := ScreenLocked()
	t.Logf("ScreenLocked() = %v", locked)
}
