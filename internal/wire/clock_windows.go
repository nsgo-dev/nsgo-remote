//go:build windows

package wire

import (
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	queryPerformanceCounter = kernel32.NewProc("QueryPerformanceCounter")
	queryPerformanceFreq    = kernel32.NewProc("QueryPerformanceFrequency")
	qpcFreqOnce             sync.Once
	qpcFreq                 int64
)

func performanceFrequency() int64 {
	qpcFreqOnce.Do(func() {
		queryPerformanceFreq.Call(uintptr(unsafe.Pointer(&qpcFreq)))
	})
	return qpcFreq
}

func performanceCounter() int64 {
	var n int64
	queryPerformanceCounter.Call(uintptr(unsafe.Pointer(&n)))
	return n
}

// sessionClock uses QueryPerformanceCounter on Windows because Go's
// time.Now monotonic clock ticks at the system interrupt interval (~15.6 ms),
// which rounds short round trips to zero.
type sessionClock struct {
	start time.Time
	qpc   int64
	freq  int64
}

func newSessionClock() sessionClock {
	return sessionClock{
		start: time.Now(),
		qpc:   performanceCounter(),
		freq:  performanceFrequency(),
	}
}

func (c *sessionClock) now() int64 {
	if c.freq <= 0 {
		return int64(time.Since(c.start))
	}
	d := performanceCounter() - c.qpc
	return (d/c.freq)*1e9 + (d%c.freq)*1e9/c.freq
}

func (c *sessionClock) at(t time.Time) int64 {
	return int64(t.Sub(c.start))
}
