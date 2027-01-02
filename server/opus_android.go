//go:build android && !cgo

package server

import "errors"

// NewOpusEncoder fails: NSGo Media loads its libraries through purego, which
// needs cgo on Android. Config.AudioEncoder can open another encoder.
func NewOpusEncoder() (AudioEncoder, error) {
	return nil, errors.New("server: no Opus encoder on Android without cgo")
}
