//go:build unix

package dbus

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// Conn is a connection to a message bus.
type Conn struct {
	conn   *net.UnixConn
	unique string

	wmu    sync.Mutex
	serial uint32

	mu      sync.Mutex
	pending map[uint32]chan *Message
	subs    map[*subscription]struct{}
	serve   Handler
	err     error
	done    chan struct{}
}

// Handler answers a method call with a reply's signature and body, or an
// error, whose name an *Error gives.
type Handler func(m *Message) (sig string, body []any, err error)

// Match picks the signals a subscription receives; empty fields match any.
type Match struct {
	Sender    string
	Path      ObjectPath
	Interface string
	Member    string
}

func (m Match) rule() string {
	parts := []string{"type='signal'"}
	add := func(k, v string) {
		if v != "" {
			parts = append(parts, k+"='"+v+"'")
		}
	}
	add("sender", m.Sender)
	add("path", string(m.Path))
	add("interface", m.Interface)
	add("member", m.Member)
	return strings.Join(parts, ",")
}

// matches reports whether signal s matches, but for the sender, which the
// bus checks by its well-known name.
func (m Match) matches(s *Message) bool {
	return (m.Path == "" || m.Path == s.Path) &&
		(m.Interface == "" || m.Interface == s.Interface) &&
		(m.Member == "" || m.Member == s.Member)
}

type subscription struct {
	match Match
	ch    chan *Message
}

// SessionBusAddress returns the session bus's address: the environment's
// DBUS_SESSION_BUS_ADDRESS, else the bus in the user's runtime directory.
func SessionBusAddress() string {
	if a := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); a != "" {
		return a
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	return "unix:path=" + dir + "/bus"
}

// SessionBus connects to the session bus.
func SessionBus() (*Conn, error) { return Dial(SessionBusAddress()) }

// Dial connects to the bus at a D-Bus address of a Unix socket, trying each
// of a list separated by semicolons.
func Dial(address string) (*Conn, error) {
	var errs []error
	for _, a := range strings.Split(address, ";") {
		transport, params, _ := strings.Cut(a, ":")
		if transport != "unix" {
			errs = append(errs, fmt.Errorf("dbus: unsupported transport in %q", a))
			continue
		}
		var path string
		for _, kv := range strings.Split(params, ",") {
			k, v, _ := strings.Cut(kv, "=")
			switch k {
			case "path":
				path = unescape(v)
			case "abstract":
				path = "@" + unescape(v)
			}
		}
		if path == "" {
			errs = append(errs, fmt.Errorf("dbus: no socket in %q", a))
			continue
		}
		c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		conn, err := New(c)
		if err != nil {
			c.Close()
			errs = append(errs, err)
			continue
		}
		return conn, nil
	}
	return nil, fmt.Errorf("dbus: connecting to %s: %w", address, errors.Join(errs...))
}

func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// New authenticates on c as this process's user, asking to pass file
// descriptors, and says hello to the bus.
func New(c *net.UnixConn) (*Conn, error) {
	if err := auth(c); err != nil {
		return nil, err
	}
	conn := &Conn{
		conn:    c,
		pending: map[uint32]chan *Message{},
		subs:    map[*subscription]struct{}{},
		done:    make(chan struct{}),
	}
	go conn.read()
	reply, err := conn.Call(context.Background(), "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "Hello", "")
	if err != nil {
		conn.Close()
		return nil, err
	}
	if len(reply.Body) > 0 {
		conn.unique, _ = reply.Body[0].(string)
	}
	return conn, nil
}

// auth runs the EXTERNAL mechanism and agrees to pass descriptors.
func auth(c *net.UnixConn) error {
	r := bufio.NewReader(c)
	uid := hex.EncodeToString([]byte(strconv.Itoa(os.Getuid())))
	if _, err := c.Write([]byte("\x00AUTH EXTERNAL " + uid + "\r\n")); err != nil {
		return err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "OK ") {
		return fmt.Errorf("dbus: the bus refused authentication: %s", strings.TrimSpace(line))
	}
	if _, err := c.Write([]byte("NEGOTIATE_UNIX_FD\r\n")); err != nil {
		return err
	}
	if line, err = r.ReadString('\n'); err != nil {
		return err
	}
	if !strings.HasPrefix(line, "AGREE_UNIX_FD") {
		return fmt.Errorf("dbus: the bus passes no file descriptors: %s", strings.TrimSpace(line))
	}
	if r.Buffered() > 0 {
		return errors.New("dbus: the bus spoke before BEGIN")
	}
	_, err = c.Write([]byte("BEGIN\r\n"))
	return err
}

// Unique returns the connection's unique name on the bus.
func (c *Conn) Unique() string { return c.unique }

// Done is closed once the connection ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Close closes the connection.
func (c *Conn) Close() error {
	c.fail(errors.New("dbus: the connection closed"))
	return c.conn.Close()
}

func (c *Conn) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.err = err
	close(c.done)
	for serial, ch := range c.pending {
		close(ch)
		delete(c.pending, serial)
	}
	for s := range c.subs {
		close(s.ch)
		delete(c.subs, s)
	}
}

// read receives messages until the connection fails: replies go to their
// calls and signals to the subscriptions they match.
func (c *Conn) read() {
	var buf []byte
	var fds []int
	chunk := make([]byte, 64<<10)
	oob := make([]byte, syscall.CmsgSpace(253*4))
	for {
		n, oobn, _, _, err := c.conn.ReadMsgUnix(chunk, oob)
		if oobn > 0 {
			fds = append(fds, rights(oob[:oobn])...)
		}
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if err != nil {
			closeFDs(fds)
			c.fail(err)
			c.conn.Close()
			return
		}
		for len(buf) >= 16 {
			size, err := MessageSize(buf)
			if err != nil {
				closeFDs(fds)
				c.fail(err)
				c.conn.Close()
				return
			}
			if len(buf) < size {
				break
			}
			m, used, err := DecodeMessage(buf[:size], fds)
			fds = fds[used:]
			buf = buf[size:]
			if err != nil {
				continue
			}
			c.dispatch(m)
		}
		if len(buf) == 0 {
			buf = nil
		}
	}
}

func rights(oob []byte) []int {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return nil
	}
	var fds []int
	for _, m := range msgs {
		if f, err := syscall.ParseUnixRights(&m); err == nil {
			fds = append(fds, f...)
		}
	}
	return fds
}

// CloseFDs closes the descriptors m carried, for a message nobody reads.
func (m *Message) CloseFDs() { closeFDs(m.FDs) }

func closeFDs(fds []int) {
	for _, fd := range fds {
		syscall.Close(fd)
	}
}

func (c *Conn) dispatch(m *Message) {
	switch m.Type {
	case TypeMethodReturn, TypeError:
		c.mu.Lock()
		ch := c.pending[m.ReplySerial]
		delete(c.pending, m.ReplySerial)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		} else {
			closeFDs(m.FDs)
		}
	case TypeSignal:
		closeFDs(m.FDs)
		c.mu.Lock()
		for s := range c.subs {
			if s.match.matches(m) {
				select {
				case s.ch <- m:
				default:
				}
			}
		}
		c.mu.Unlock()
	case TypeMethodCall:
		closeFDs(m.FDs)
		c.mu.Lock()
		h := c.serve
		c.mu.Unlock()
		reply := &Message{Type: TypeMethodReturn}
		err := error(&Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Message: "no methods here"})
		if h != nil {
			reply.Signature, reply.Body, err = h(m)
		}
		if m.Flags&FlagNoReplyExpected != 0 {
			return
		}
		if err != nil {
			reply = &Message{Type: TypeError, ErrorName: "org.freedesktop.DBus.Error.Failed", Signature: "s", Body: []any{err.Error()}}
			if e := (*Error)(nil); errors.As(err, &e) {
				reply.ErrorName, reply.Body = e.Name, []any{e.Message}
			}
		}
		reply.ReplySerial, reply.Destination = m.Serial, m.Sender
		c.send(reply)
	}
}

// Serve answers the method calls this connection receives with h, one after
// another in their order. The connection's reader runs h, so h must not wait
// for the bus; what it sends goes out before its reply.
func (c *Conn) Serve(h Handler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.serve = h
}

// Emit sends a signal from the object at path.
func (c *Conn) Emit(path ObjectPath, iface, member, sig string, args ...any) error {
	_, err := c.send(&Message{
		Type: TypeSignal, Flags: FlagNoReplyExpected, Path: path,
		Interface: iface, Member: member, Signature: sig, Body: args,
	})
	return err
}

// send writes m with the next serial and returns it.
func (c *Conn) send(m *Message) (uint32, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.serial++
	m.Serial = c.serial
	data, fds, err := m.Encode()
	if err != nil {
		return 0, err
	}
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	if _, _, err := c.conn.WriteMsgUnix(data, oob, nil); err != nil {
		return 0, err
	}
	return m.Serial, nil
}

// Call calls a method with args by sig and waits for its reply, whose error
// it returns as an *Error.
func (c *Conn) Call(ctx context.Context, dest string, path ObjectPath, iface, member, sig string, args ...any) (*Message, error) {
	ch := make(chan *Message, 1)
	m := &Message{
		Type: TypeMethodCall, Destination: dest, Path: path,
		Interface: iface, Member: member, Signature: sig, Body: args,
	}
	// The reply may come before send returns, so the call waits for it
	// under the next serial.
	c.wmu.Lock()
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		c.wmu.Unlock()
		return nil, c.err
	}
	serial := c.serial + 1
	c.pending[serial] = ch
	c.mu.Unlock()
	c.serial++
	m.Serial = serial
	data, fds, err := m.Encode()
	if err == nil {
		var oob []byte
		if len(fds) > 0 {
			oob = syscall.UnixRights(fds...)
		}
		_, _, err = c.conn.WriteMsgUnix(data, oob, nil)
	}
	c.wmu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, serial)
		c.mu.Unlock()
		return nil, err
	}
	select {
	case r, ok := <-ch:
		if !ok {
			c.mu.Lock()
			defer c.mu.Unlock()
			return nil, c.err
		}
		if r.Type == TypeError {
			closeFDs(r.FDs)
			return nil, replyError(r)
		}
		return r, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, serial)
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Notify calls a method with args by sig, asking for no reply, so calls
// keep their order without waiting for each other.
func (c *Conn) Notify(dest string, path ObjectPath, iface, member, sig string, args ...any) error {
	_, err := c.send(&Message{
		Type: TypeMethodCall, Flags: FlagNoReplyExpected, Destination: dest, Path: path,
		Interface: iface, Member: member, Signature: sig, Body: args,
	})
	return err
}

// Subscribe asks the bus for the signals m matches and returns a channel
// receiving them, closed when the connection ends, and a function that ends
// the subscription. A full channel drops signals.
func (c *Conn) Subscribe(ctx context.Context, m Match) (<-chan *Message, func(), error) {
	s := &subscription{match: m, ch: make(chan *Message, 16)}
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return nil, nil, c.err
	}
	c.subs[s] = struct{}{}
	c.mu.Unlock()
	rule := m.rule()
	stop := func() {
		c.mu.Lock()
		_, ok := c.subs[s]
		delete(c.subs, s)
		c.mu.Unlock()
		if ok {
			c.Notify("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "RemoveMatch", "s", rule)
		}
	}
	if _, err := c.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "AddMatch", "s", rule); err != nil {
		c.mu.Lock()
		delete(c.subs, s)
		c.mu.Unlock()
		return nil, nil, err
	}
	return s.ch, stop, nil
}

// Property reads an object's property.
func (c *Conn) Property(ctx context.Context, dest string, path ObjectPath, iface, name string) (any, error) {
	r, err := c.Call(ctx, dest, path, "org.freedesktop.DBus.Properties", "Get", "ss", iface, name)
	if err != nil {
		return nil, err
	}
	if len(r.Body) != 1 {
		return nil, fmt.Errorf("dbus: %s.%s has no value", iface, name)
	}
	v, ok := r.Body[0].(Variant)
	if !ok {
		return nil, fmt.Errorf("dbus: %s.%s is no variant", iface, name)
	}
	return v.Value, nil
}
