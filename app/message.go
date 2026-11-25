package main

import (
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/oneo-me/nsgo-remote/app/locales"
	"github.com/oneo-me/nsgo-remote/client"
)

// detailLines is how many of a command's last lines of standard error a
// message shows.
const detailLines = 12

// message says why a connection failed or a session ended: a sentence, and
// what the command wrote to standard error.
type message struct {
	Title, Detail string
}

// describe says why err ended the connection, before its session started
// when handshake is true.
func describe(cx *core.Scope, err error, handshake bool) message {
	var m message
	var exit *exitError
	if errors.As(err, &exit) {
		m.Detail = lastLines(exit.Stderr, detailLines)
	}
	var closed *client.ClosedError
	var version *client.VersionError
	var start *startError
	var dial *dialError
	var netErr net.Error
	switch {
	case errors.As(err, &closed) && handshake:
		m.Title = locales.ServerRefused(cx, closed.Reason)
	case errors.As(err, &closed):
		m.Title = locales.ServerEnded(cx, closed.Reason)
	case errors.As(err, &version):
		m.Title = locales.VersionMismatch(cx)
	case exit != nil && exit.Code < 0:
		m.Title = locales.CommandStopped(cx)
	case exit != nil && exit.Code > 0:
		m.Title = locales.CommandExited(cx, strconv.Itoa(exit.Code))
	case errors.As(err, &start):
		m.Title = locales.CommandNotRun(cx, start.Err.Error())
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
		m.Title = locales.NoSession(cx, cause(err).Error())
	default:
		m.Title = locales.SessionFailed(cx, cause(err).Error())
	}
	return m
}

// cause is the session's error under what a command stream added.
func cause(err error) error {
	var exit *exitError
	if errors.As(err, &exit) {
		return exit.Err
	}
	return err
}

// lost reports a stream that ended or broke under the session.
func lost(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, os.ErrClosed) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}

// lastLines is the last n lines of s.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
