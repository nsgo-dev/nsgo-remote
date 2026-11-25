//go:build !windows

package wire

import "time"

// sessionClock is a monotonic clock starting at zero when the connection opens.
type sessionClock struct {
	start time.Time
}

func newSessionClock() sessionClock {
	return sessionClock{start: time.Now()}
}

func (c *sessionClock) now() int64 {
	return int64(time.Since(c.start))
}

func (c *sessionClock) at(t time.Time) int64 {
	return int64(t.Sub(c.start))
}
