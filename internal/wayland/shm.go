//go:build linux

package wayland

import (
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

// Requests of wl_shm, wl_shm_pool and wl_buffer, by opcode.
const (
	shmCreatePool    = 0
	poolCreateBuffer = 0
	poolDestroy      = 1
	bufferDestroy    = 0
)

// Pixel formats of wl_shm: the first two are wl_shm's own codes, the others
// DRM's fourcc ones. All are little-endian words, so ARGB8888 and XRGB8888
// lie in memory as B, G, R, A bytes.
const (
	FormatARGB8888 uint32 = 0
	FormatXRGB8888 uint32 = 1
	FormatABGR8888 uint32 = 0x34324241
	FormatXBGR8888 uint32 = 0x34324258
)

// Buffer is a wl_buffer of shared memory the compositor copies into.
type Buffer struct {
	ID                    uint32
	Width, Height, Stride int
	Format                uint32
	// Data is the buffer's memory, mapped until Destroy.
	Data []byte
	conn *Conn
}

// NewBuffer makes a buffer of width × height pixels in format, rows stride
// bytes apart, from wl_shm object shm.
func (c *Conn) NewBuffer(shm uint32, width, height, stride int, format uint32) (*Buffer, error) {
	size := stride * height
	if width <= 0 || height <= 0 || size <= 0 {
		return nil, fmt.Errorf("wayland: a buffer of %dx%d pixels", width, height)
	}
	f, err := SharedFile(nil)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := f.Truncate(int64(size)); err != nil {
		return nil, fmt.Errorf("wayland: %w", err)
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("wayland: mapping a buffer: %w", err)
	}
	pool := c.NewObject(nil)
	c.Request(shm, shmCreatePool, pool, FD(f.Fd()), int32(size))
	id := c.NewObject(nil)
	c.Request(pool, poolCreateBuffer, id, int32(0), int32(width), int32(height), int32(stride), format)
	if err := c.Request(pool, poolDestroy); err != nil {
		syscall.Munmap(data)
		return nil, err
	}
	return &Buffer{ID: id, Width: width, Height: height, Stride: stride, Format: format, Data: data, conn: c}, nil
}

// Destroy destroys the buffer and unmaps its memory, which must no longer
// be read.
func (b *Buffer) Destroy() {
	b.conn.Request(b.ID, bufferDestroy)
	if b.Data != nil {
		syscall.Munmap(b.Data)
		b.Data = nil
	}
}

// Monotonic returns the time of a timestamp of the system's monotonic clock,
// as presentation times and capture events give, on Go's clock; a timestamp
// it cannot place is taken as now.
func Monotonic(sec uint64, nsec uint32) time.Time {
	now := time.Now()
	var ts syscall.Timespec
	const clockMonotonic = 1
	if _, _, e := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, clockMonotonic, uintptr(unsafe.Pointer(&ts)), 0); e != 0 {
		return now
	}
	ago := time.Duration(ts.Nano()) - (time.Duration(sec)*time.Second + time.Duration(nsec))
	if ago < 0 || ago > time.Second {
		return now
	}
	return now.Add(-ago)
}
