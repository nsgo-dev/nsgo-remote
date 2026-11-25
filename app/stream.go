package main

import (
	"context"
	"io"
	"net"
	"time"
)

// dialTimeout bounds dialing a server.
const dialTimeout = 10 * time.Second

// openStream dials c's address. Tests replace it.
var openStream = func(ctx context.Context, c Connection) (io.ReadWriteCloser, error) {
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", c.Address)
	if err != nil {
		return nil, &dialError{Address: c.Address, Err: err}
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	return conn, nil
}

// dialError is an address that could not be reached.
type dialError struct {
	Address string
	Err     error
}

func (e *dialError) Error() string { return "dialing " + e.Address + ": " + e.Err.Error() }
func (e *dialError) Unwrap() error { return e.Err }
