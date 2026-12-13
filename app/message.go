package main

import (
	"errors"
	"io"
	"net"
	"os"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/oneo-me/nsgo-remote/app/locales"
	"github.com/oneo-me/nsgo-remote/client"
)

// describe says why err ended the connection, before its session started
// when handshake is true.
func describe(cx *core.Scope, err error, handshake bool) string {
	var closed *client.ClosedError
	var version *client.VersionError
	var dial *dialError
	var netErr net.Error
	switch {
	case errors.As(err, &closed) && handshake:
		return locales.ServerRefused(cx, closed.Reason)
	case errors.As(err, &closed):
		return locales.ServerEnded(cx, closed.Reason)
	case errors.As(err, &version):
		return locales.VersionMismatch(cx)
	case errors.As(err, &dial) && refusedErr(err):
		return locales.Refused(cx, dial.Address)
	case errors.As(err, &dial) && errors.As(err, &netErr) && netErr.Timeout():
		return locales.NoAnswer(cx, dial.Address)
	case errors.As(err, &dial):
		return locales.Unreachable(cx, dial.Address, dial.Err.Error())
	case errors.Is(err, client.ErrTimeout):
		return locales.ServerSilent(cx)
	case lost(err):
		return locales.ConnectionLost(cx)
	case handshake:
		return locales.NoSession(cx, err.Error())
	default:
		return locales.SessionFailed(cx, err.Error())
	}
}

// lost reports a stream that ended or broke under the session.
func lost(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, os.ErrClosed) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}
