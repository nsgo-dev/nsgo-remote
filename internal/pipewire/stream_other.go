//go:build !linux || android

package pipewire

import (
	"errors"
	"os"
)

// Stream is a PipeWire stream, which only Linux receives.
type Stream struct{}

// Open fails: PipeWire streams need Linux.
func Open(fd int, node uint32, cursor bool, h Handler) (*Stream, error) {
	os.NewFile(uintptr(fd), "pipewire").Close()
	return nil, errors.New("pipewire: streams need Linux")
}

// Close does nothing.
func (*Stream) Close() {}

// OpenAudio fails: PipeWire streams need Linux.
func OpenAudio(h AudioHandler) (*Stream, error) {
	return nil, errors.New("pipewire: streams need Linux")
}
