//go:build windows

package windows

import (
	"errors"
	"syscall"
	"testing"
)

func TestAttachInputDesktopLogic(t *testing.T) {
	t.Run("same_desktop_skips_set_and_closes_input", func(t *testing.T) {
		var setCalled bool
		var closed []uintptr
		name, changed, err := attachInputDesktop(desktopOps{
			openInput: func() (uintptr, error) { return 200, nil },
			current:   func() uintptr { return 100 },
			name: func(h uintptr) (string, error) {
				switch h {
				case 100:
					return "Default", nil
				case 200:
					return "default", nil
				default:
					return "", errors.New("unknown")
				}
			},
			set:   func(uintptr) error { setCalled = true; return nil },
			close: func(h uintptr) { closed = append(closed, h) },
		})
		if err != nil || changed || name != "default" {
			t.Fatalf("got (%q, %v, %v), want (\"default\", false, nil)", name, changed, err)
		}
		if setCalled {
			t.Error("SetThreadDesktop was called despite matching desktop name")
		}
		if len(closed) != 1 || closed[0] != 200 {
			t.Errorf("closed = %v, want [200]", closed)
		}
	})

	t.Run("switch_sets_and_closes_old_handle", func(t *testing.T) {
		var setTo uintptr
		var closed []uintptr
		name, changed, err := attachInputDesktop(desktopOps{
			openInput: func() (uintptr, error) { return 200, nil },
			current:   func() uintptr { return 100 },
			name: func(h uintptr) (string, error) {
				if h == 100 {
					return "Default", nil
				}
				return "Winlogon", nil
			},
			set:   func(h uintptr) error { setTo = h; return nil },
			close: func(h uintptr) { closed = append(closed, h) },
		})
		if err != nil || !changed || name != "Winlogon" {
			t.Fatalf("got (%q, %v, %v), want (\"Winlogon\", true, nil)", name, changed, err)
		}
		if setTo != 200 {
			t.Errorf("SetThreadDesktop(%d), want 200", setTo)
		}
		if len(closed) != 1 || closed[0] != 100 {
			t.Errorf("closed = %v, want [100]", closed)
		}
	})

	t.Run("access_denied_returns_error_cleanly", func(t *testing.T) {
		accessDenied := syscall.Errno(5)
		var setCalled, closeCalled bool
		name, changed, err := attachInputDesktop(desktopOps{
			openInput: func() (uintptr, error) { return 0, accessDenied },
			current:   func() uintptr { return 100 },
			name:      func(uintptr) (string, error) { return "Default", nil },
			set:       func(uintptr) error { setCalled = true; return nil },
			close:     func(uintptr) { closeCalled = true },
		})
		if !errors.Is(err, accessDenied) || changed || name != "" {
			t.Fatalf("got (%q, %v, %v), want (\"\", false, ERROR_ACCESS_DENIED)", name, changed, err)
		}
		if setCalled || closeCalled {
			t.Errorf("unexpected set=%v close=%v on OpenInputDesktop failure", setCalled, closeCalled)
		}
	})

	t.Run("set_failure_closes_input_handle", func(t *testing.T) {
		setErr := syscall.Errno(170)
		var closed []uintptr
		name, changed, err := attachInputDesktop(desktopOps{
			openInput: func() (uintptr, error) { return 200, nil },
			current:   func() uintptr { return 100 },
			name: func(h uintptr) (string, error) {
				if h == 100 {
					return "Default", nil
				}
				return "Winlogon", nil
			},
			set:   func(uintptr) error { return setErr },
			close: func(h uintptr) { closed = append(closed, h) },
		})
		if !errors.Is(err, setErr) || changed || name != "Default" {
			t.Fatalf("got (%q, %v, %v), want (\"Default\", false, %v)", name, changed, err, setErr)
		}
		if len(closed) != 1 || closed[0] != 200 {
			t.Errorf("closed = %v, want [200]", closed)
		}
	})
}

func TestOpenInputDesktopWithFallback(t *testing.T) {
	t.Run("maximum_allowed_succeeds", func(t *testing.T) {
		var masks []uintptr
		h, err := openInputDesktopWithFallback(func(access uintptr) (uintptr, error) {
			masks = append(masks, access)
			return 123, nil
		})
		if err != nil || h != 123 {
			t.Fatalf("got (%d, %v), want (123, nil)", h, err)
		}
		if len(masks) != 1 || masks[0] != maximumAllowed {
			t.Errorf("masks = %#x, want [%#x]", masks, maximumAllowed)
		}
	})

	t.Run("falls_back_to_explicit_mask", func(t *testing.T) {
		var masks []uintptr
		h, err := openInputDesktopWithFallback(func(access uintptr) (uintptr, error) {
			masks = append(masks, access)
			if access == maximumAllowed {
				return 0, syscall.Errno(5)
			}
			return 456, nil
		})
		if err != nil || h != 456 {
			t.Fatalf("got (%d, %v), want (456, nil)", h, err)
		}
		if len(masks) != 2 || masks[0] != maximumAllowed || masks[1] != desktopFallbackAccess {
			t.Errorf("masks = %#x, want [%#x, %#x]", masks, maximumAllowed, desktopFallbackAccess)
		}
	})

	t.Run("both_fail_returns_error", func(t *testing.T) {
		denied := syscall.Errno(5)
		h, err := openInputDesktopWithFallback(func(uintptr) (uintptr, error) {
			return 0, denied
		})
		if h != 0 || !errors.Is(err, denied) {
			t.Fatalf("got (%d, %v), want (0, ERROR_ACCESS_DENIED)", h, err)
		}
	})
}

func TestDesktopThreadAndWin32Helpers(t *testing.T) {
	WakeDisplay()

	if err := sendSAS.Find(); err != nil {
		t.Errorf("sas.dll SendSAS not found: %v", err)
	}

	th := NewDesktopThread()
	defer th.Stop()

	var tid1, tid2 uintptr
	th.Do(func() {
		tid1, _, _ = getCurrentThreadId.Call()
		// AttachInputDesktop either succeeds (interactive desktop) or returns an
		// error cleanly (e.g. Session 0 SSH); either way it must not panic.
		name, _, err := AttachInputDesktop()
		t.Logf("AttachInputDesktop: name=%q err=%v", name, err)
	})
	th.Do(func() {
		tid2, _, _ = getCurrentThreadId.Call()
	})
	if tid1 == 0 || tid1 != tid2 {
		t.Errorf("DesktopThread thread IDs differed: %d vs %d", tid1, tid2)
	}
	th.Stop()
	// Stop is idempotent.
	th.Stop()
}
