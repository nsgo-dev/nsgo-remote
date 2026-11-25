//go:build !windows

package main

import (
	"errors"
	"syscall"
)

// refusedErr reports a connection the other end refused.
func refusedErr(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
