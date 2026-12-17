// Package clipboard reaches the server session's clipboard on each system:
// the Win32 clipboard, macOS's general pasteboard, the Wayland selection
// through data control on wlroots compositors, and the CLIPBOARD selection
// on X11.
package clipboard

import "strings"

// trimSlash drops the slash a folder's file URL ends with.
func trimSlash(p string) string {
	if len(p) > 1 {
		return strings.TrimSuffix(p, "/")
	}
	return p
}
