//go:build (!darwin && !windows) || ios

package clipboard

import "github.com/oneo-me/nsgo-remote/server"

// New returns no clipboard: this system's is yet to be reached.
func New() (server.Clipboard, error) { return nil, nil }
