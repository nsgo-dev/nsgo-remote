//go:build !windows || !amd64

package winhid

// Install fails: the driver runs only on 64-bit x86 Windows.
func Install() (reboot bool, err error) { return false, ErrUnsupported }

// Uninstall fails: the driver runs only on 64-bit x86 Windows.
func Uninstall() (reboot bool, err error) { return false, ErrUnsupported }

// Status fails: the driver runs only on 64-bit x86 Windows.
func Status() (State, error) { return State{}, ErrUnsupported }
