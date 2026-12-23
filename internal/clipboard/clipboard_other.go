//go:build (!darwin && !windows && !linux) || ios || android

package clipboard

import "github.com/nsgo-dev/nsgo-remote/server"

// New returns no clipboard: this system's is yet to be reached.
func New() (server.Clipboard, error) { return nil, nil }
