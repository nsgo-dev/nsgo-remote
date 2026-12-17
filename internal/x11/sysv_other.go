//go:build linux && !(amd64 || arm64 || arm || riscv64 || loong64)

package x11

import "errors"

func sysvSegment(int) (int, []byte, error) {
	return 0, nil, errors.New("x11: shared memory segments are not reached on this architecture")
}

func sysvRemove(int)    {}
func sysvDetach([]byte) {}
