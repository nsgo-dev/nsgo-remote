//go:build linux && (amd64 || arm64)

package x11test

import (
	"encoding/binary"
	"syscall"
	"unsafe"
)

// attach attaches System V shared memory segment id, as a server does.
func attach(id int) ([]byte, error) {
	var ds [128]byte // large enough for any architecture's shmid_ds
	if _, _, errno := syscall.Syscall(syscall.SYS_SHMCTL, uintptr(id), 2 /* IPC_STAT */, uintptr(unsafe.Pointer(&ds))); errno != 0 {
		return nil, errno
	}
	addr, _, errno := syscall.Syscall(syscall.SYS_SHMAT, uintptr(id), 0, 0)
	if errno != 0 {
		return nil, errno
	}
	// shm_segsz follows the ipc_perm of 48 bytes on 64-bit Linux.
	size := binary.NativeEndian.Uint64(ds[48:56])
	p := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
	return unsafe.Slice((*byte)(p), int(size)), nil
}

func detach(data []byte) {
	syscall.Syscall(syscall.SYS_SHMDT, uintptr(unsafe.Pointer(unsafe.SliceData(data))), 0, 0)
}
