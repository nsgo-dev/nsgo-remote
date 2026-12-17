//go:build (!darwin && !windows && !linux) || ios || android

package audio

import "github.com/oneo-me/nsgo-remote/server"

// New fails: this system has no sound capture.
func New() (server.AudioSource, error) { return nil, ErrUnsupported }
