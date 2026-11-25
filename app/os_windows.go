package main

import (
	"errors"
	"syscall"
)

// wsaeConnRefused is Winsock's WSAECONNREFUSED.
const wsaeConnRefused = syscall.Errno(10061)

// refusedErr reports a connection the other end refused.
func refusedErr(err error) bool {
	return errors.Is(err, wsaeConnRefused) || errors.Is(err, syscall.ECONNREFUSED)
}
