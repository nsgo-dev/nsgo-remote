//go:build linux && !(amd64 || arm64)

package x11test

import "errors"

func attach(int) ([]byte, error) { return nil, errors.New("x11test: no shared memory here") }
func detach([]byte)              {}
