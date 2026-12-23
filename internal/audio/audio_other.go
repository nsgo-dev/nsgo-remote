//go:build (!darwin && !windows && !linux) || ios || android

package audio

import "github.com/nsgo-dev/nsgo-remote/server"

// New fails: this system has no sound capture.
func New() (server.AudioSource, error) { return nil, ErrUnsupported }
