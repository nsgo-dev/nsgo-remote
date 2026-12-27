//go:build unix

// Package dbustest is a fake message bus for tests: one client connection
// whose method calls Go handlers answer, and signals and calls tests send.
package dbustest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
)

// Unique is the client's unique name on the fake bus.
const Unique = ":1.42"

// Handler answers a method call with a reply's signature and body, or an
// error, sent as an error reply named by *dbus.Error's Name. The bus closes
// the descriptors a reply passes once it sent them.
type Handler func(m *dbus.Message) (sig string, body []any, err error)

// Bus is the bus side of one client connection.
type Bus struct {
	conn *net.UnixConn

	wmu    sync.Mutex
	serial uint32

	mu      sync.Mutex
	methods map[string]Handler
	calls   []*dbus.Message
	signals []*dbus.Message
	replies map[uint32]chan *dbus.Message
	pool    bool

	done chan struct{}
}

// New returns a fake bus and a client connected to it, both closed when the
// test ends.
func New(t testing.TB) (*Bus, *dbus.Conn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	client, server := unixConn(t, fds[0]), unixConn(t, fds[1])
	b := &Bus{conn: server, methods: map[string]Handler{}, replies: map[uint32]chan *dbus.Message{}, done: make(chan struct{})}
	go b.serve()
	c, err := dbus.New(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Close()
		server.Close()
	})
	return b, c
}

func unixConn(t testing.TB, fd int) *net.UnixConn {
	f := os.NewFile(uintptr(fd), "dbustest")
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		t.Fatal(err)
	}
	return c.(*net.UnixConn)
}

// Handle answers calls of iface's member with h.
func (b *Bus) Handle(iface, member string, h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.methods[iface+"."+member] = h
}

// Pool answers each call from here on in a goroutine of its own, as services
// with a pool of threads do, so a handler that waits holds back no other.
func (b *Bus) Pool() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pool = true
}

// Calls returns the calls of iface's member so far, in order; an empty
// member returns all of iface's.
func (b *Bus) Calls(iface, member string) []*dbus.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*dbus.Message
	for _, m := range b.calls {
		if m.Interface == iface && (member == "" || m.Member == member) {
			out = append(out, m)
		}
	}
	return out
}

// Signals returns the signals the client sent of iface's member so far, in
// order.
func (b *Bus) Signals(iface, member string) []*dbus.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*dbus.Message
	for _, m := range b.signals {
		if m.Interface == iface && m.Member == member {
			out = append(out, m)
		}
	}
	return out
}

// Done is closed once the client has gone.
func (b *Bus) Done() <-chan struct{} { return b.done }

// Call calls a method of the client's and returns its reply, or its error
// reply as a *dbus.Error. A handler may only call with the bus's Pool.
func (b *Bus) Call(path dbus.ObjectPath, iface, member, sig string, args ...any) (*dbus.Message, error) {
	reply := make(chan *dbus.Message, 1)
	err := b.sendTo(&dbus.Message{
		Type: dbus.TypeMethodCall, Path: path, Interface: iface, Member: member,
		Sender: ":1.1", Destination: Unique, Signature: sig, Body: args,
	}, reply)
	if err != nil {
		return nil, err
	}
	select {
	case m := <-reply:
		if m.Type == dbus.TypeError {
			e := &dbus.Error{Name: m.ErrorName}
			if len(m.Body) > 0 {
				e.Message, _ = m.Body[0].(string)
			}
			return nil, e
		}
		return m, nil
	case <-b.done:
		return nil, net.ErrClosed
	}
}

// Emit sends the client a signal.
func (b *Bus) Emit(path dbus.ObjectPath, iface, member, sig string, args ...any) error {
	return b.send(&dbus.Message{
		Type: dbus.TypeSignal, Path: path, Interface: iface, Member: member,
		Sender: ":1.1", Signature: sig, Body: args,
	})
}

func (b *Bus) send(m *dbus.Message) error { return b.sendTo(m, nil) }

// sendTo sends m, whose reply goes to reply unless that is nil.
func (b *Bus) sendTo(m *dbus.Message, reply chan *dbus.Message) error {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	b.serial++
	m.Serial = b.serial
	if reply != nil {
		b.mu.Lock()
		b.replies[m.Serial] = reply
		b.mu.Unlock()
	}
	data, fds, err := m.Encode()
	if err != nil {
		return err
	}
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	_, _, err = b.conn.WriteMsgUnix(data, oob, nil)
	for _, fd := range fds {
		syscall.Close(fd)
	}
	return err
}

func (b *Bus) serve() {
	defer close(b.done)
	r := bufio.NewReader(b.conn)
	if c, err := r.ReadByte(); err != nil || c != 0 {
		return
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch line = strings.TrimSpace(line); {
		case strings.HasPrefix(line, "AUTH EXTERNAL"):
			b.conn.Write([]byte("OK 0123456789abcdef0123456789abcdef\r\n"))
		case line == "NEGOTIATE_UNIX_FD":
			b.conn.Write([]byte("AGREE_UNIX_FD\r\n"))
		case line == "BEGIN":
			b.messages(r)
			return
		default:
			b.conn.Write([]byte("ERROR\r\n"))
		}
	}
}

// messages answers the client's calls and keeps its signals and replies; the
// client sends no descriptors.
func (b *Bus) messages(r *bufio.Reader) {
	head := make([]byte, 16)
	for {
		if _, err := io.ReadFull(r, head); err != nil {
			return
		}
		size, err := dbus.MessageSize(head)
		if err != nil {
			return
		}
		data := make([]byte, size)
		copy(data, head)
		if _, err := io.ReadFull(r, data[16:]); err != nil {
			return
		}
		m, _, err := dbus.DecodeMessage(data, nil)
		if err != nil {
			continue
		}
		b.mu.Lock()
		pool := b.pool
		switch m.Type {
		case dbus.TypeSignal:
			b.signals = append(b.signals, m)
		case dbus.TypeMethodReturn, dbus.TypeError:
			if reply := b.replies[m.ReplySerial]; reply != nil {
				reply <- m
				delete(b.replies, m.ReplySerial)
			}
		}
		b.mu.Unlock()
		if m.Type != dbus.TypeMethodCall {
			continue
		}
		if pool {
			go b.call(m)
		} else {
			b.call(m)
		}
	}
}

func (b *Bus) call(m *dbus.Message) {
	var sig string
	var body []any
	var err error
	switch m.Interface + "." + m.Member {
	case "org.freedesktop.DBus.Hello":
		sig, body = "s", []any{Unique}
	case "org.freedesktop.DBus.AddMatch", "org.freedesktop.DBus.RemoveMatch":
	default:
		b.mu.Lock()
		b.calls = append(b.calls, m)
		h := b.methods[m.Interface+"."+m.Member]
		b.mu.Unlock()
		if h == nil {
			err = &dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Message: fmt.Sprintf("no %s.%s", m.Interface, m.Member)}
		} else {
			sig, body, err = h(m)
		}
	}
	if m.Flags&dbus.FlagNoReplyExpected != 0 {
		return
	}
	reply := &dbus.Message{Type: dbus.TypeMethodReturn, ReplySerial: m.Serial, Destination: Unique, Sender: "org.freedesktop.DBus", Signature: sig, Body: body}
	if err != nil {
		var de *dbus.Error
		if !errors.As(err, &de) {
			de = &dbus.Error{Name: "org.freedesktop.DBus.Error.Failed", Message: err.Error()}
		}
		reply = &dbus.Message{Type: dbus.TypeError, ReplySerial: m.Serial, Destination: Unique, ErrorName: de.Name, Signature: "s", Body: []any{de.Message}}
	}
	b.send(reply)
}
