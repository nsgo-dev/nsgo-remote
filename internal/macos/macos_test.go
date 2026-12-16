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

func TestScreenLockedFromDict(t *testing.T) {
	cases := []struct {
		name    string
		hasDict bool
		vals    map[string]bool
		want    bool
	}{
		{
			name:    "nil_dict_login_window_or_ssh",
			hasDict: false,
			want:    true,
		},
		{
			name:    "screen_is_locked_true",
			hasDict: true,
			vals: map[string]bool{
				"CGSSessionScreenIsLocked": true,
				"kCGSSessionOnConsoleKey":  true,
				"kCGSessionLoginDoneKey":   true,
			},
			want: true,
		},
		{
			name:    "off_console_false",
			hasDict: true,
			vals: map[string]bool{
				"kCGSSessionOnConsoleKey": false,
				"kCGSessionLoginDoneKey":  true,
			},
			want: true,
		},
		{
			name:    "login_done_key_false",
			hasDict: true,
			vals: map[string]bool{
				"kCGSSessionOnConsoleKey": true,
				"kCGSessionLoginDoneKey":  false,
			},
			want: true,
		},
		{
			name:    "login_done_short_key_false",
			hasDict: true,
			vals: map[string]bool{
				"kCGSSessionOnConsoleKey": true,
				"kCGSessionLoginDone":     false,
			},
			want: true,
		},
		{
			name:    "normal_unlocked_desktop",
			hasDict: true,
			vals: map[string]bool{
				"CGSSessionScreenIsLocked": false,
				"kCGSSessionOnConsoleKey":  true,
				"kCGSessionLoginDoneKey":   true,
			},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := screenLockedFromDict(tc.hasDict, func(key string) (bool, bool) {
				v, ok := tc.vals[key]
				return v, ok
			})
			if got != tc.want {
				t.Fatalf("screenLockedFromDict(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}
