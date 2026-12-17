//go:build !windows

package host

// desktopDir returns the desktop of the user running the host.
func desktopDir() (string, error) { return homeDesktop() }
