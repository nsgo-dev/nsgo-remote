//go:build unix && (!linux || android)

package portal

import (
	"errors"
	"syscall"
)

func eisAvailable() bool { return false }

func openEIS(fd int, mappingID string) (eisInput, error) {
	syscall.Close(fd)
	return nil, errors.New("portal: libei is only supported on Linux")
}
