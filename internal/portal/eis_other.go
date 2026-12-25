//go:build unix && (!linux || android)

package portal

import (
	"context"
	"errors"
	"syscall"
)

func eisAvailable() bool { return false }

func openEIS(_ context.Context, fd int, mappingID string) (eisInput, error) {
	syscall.Close(fd)
	return nil, errors.New("portal: libei is only supported on Linux")
}
