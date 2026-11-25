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

// message says why a connection failed or a session ended.
type message struct {
	Title string
}

// describe says why err ended the connection, before its session started
// when handshake is true.
func describe(cx *core.Scope, err error, handshake bool) message {
	var m message
	var closed *client.ClosedError
	var version *client.VersionError
	var dial *dialError
	var netErr net.Error
	switch {
	case errors.As(err, &closed) && handshake:
		m.Title = locales.ServerRefused(cx, closed.Reason)
	case errors.As(err, &closed):
		m.Title = locales.ServerEnded(cx, closed.Reason)
	case errors.As(err, &version):
		m.Title = locales.VersionMismatch(cx)
	case errors.As(err, &dial) && refusedErr(err):
		m.Title = locales.Refused(cx, dial.Address)
	case errors.As(err, &dial) && errors.As(err, &netErr) && netErr.Timeout():
		m.Title = locales.NoAnswer(cx, dial.Address)
	case errors.As(err, &dial):
		m.Title = locales.Unreachable(cx, dial.Address, dial.Err.Error())
	case errors.Is(err, client.ErrTimeout):
		m.Title = locales.ServerSilent(cx)
	case lost(err):
		m.Title = locales.ConnectionLost(cx)
	case handshake:
		m.Title = locales.NoSession(cx, err.Error())
	default:
		m.Title = locales.SessionFailed(cx, err.Error())
	}
	return m
}

// lost reports a stream that ended or broke under the session.
func lost(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, os.ErrClosed) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}
