//go:build linux && (amd64 || arm64 || arm || riscv64 || loong64)

package x11

import (
	"fmt"
	"syscall"
	"unsafe"
)

const (
	ipcPrivate = 0
	ipcCreat   = 0o1000
	ipcRmid    = 0
)

// sysvSegment makes a System V shared memory segment of size bytes only
// this user reaches, and attaches it.
func sysvSegment(size int) (id int, data []byte, err error) {
	r, _, errno := syscall.Syscall(syscall.SYS_SHMGET, ipcPrivate, uintptr(size), ipcCreat|0o600)
	if errno != 0 {
		return 0, nil, fmt.Errorf("x11: making a shared memory segment: %w", errno)
	}
	id = int(r)
	addr, _, errno := syscall.Syscall(syscall.SYS_SHMAT, uintptr(id), 0, 0)
	if errno != 0 {
		sysvRemove(id)
		return 0, nil, fmt.Errorf("x11: attaching a shared memory segment: %w", errno)
	}
	p := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
	return id, unsafe.Slice((*byte)(p), size), nil
}

// sysvRemove marks segment id to go once every process detached it.
func sysvRemove(id int) {
	syscall.Syscall(syscall.SYS_SHMCTL, uintptr(id), ipcRmid, 0)
}

// sysvDetach detaches the segment mapped at data.
func sysvDetach(data []byte) {
	syscall.Syscall(syscall.SYS_SHMDT, uintptr(unsafe.Pointer(unsafe.SliceData(data))), 0, 0)
}
