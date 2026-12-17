//go:build linux

// Package wayland is a Wayland client on the wire protocol, in Go without
// libwayland, for the Linux backends that speak wlroots' protocols.
package wayland

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// Fixed is a wl_fixed_t, a signed 24.8 fixed-point number.
type Fixed float64

// FD is a file descriptor a request passes to the compositor.
type FD int

// Handler takes the events of an object.
type Handler func(e *Event)

// Conn is a connection to the compositor. Requests may come from any
// goroutine; events are read by whichever calls Roundtrip or Dispatch, one
// at a time.
type Conn struct {
	c *net.UnixConn

	wmu sync.Mutex

	mu       sync.Mutex
	handlers map[uint32]Handler
	next     uint32
	err      error

	// in holds bytes read but not yet dispatched, and fds the fds that came
	// with them, in order.
	in  []byte
	fds []int

	registry uint32
	globals  []Global
	// onGlobal hears globals the compositor adds or removes later.
	onGlobal func(g Global, added bool)
}

// Global is an interface the compositor offers.
type Global struct {
	Name      uint32
	Interface string
	Version   uint32
}

// display is wl_display's object ID.
const display = 1

// Connect connects to the compositor named by WAYLAND_DISPLAY, or without it
// to the first wayland-N socket in the user's runtime directory, as a server
// started over SSH has no WAYLAND_DISPLAY; then it lists the globals.
func Connect() (*Conn, error) {
	c, err := dial()
	if err != nil {
		return nil, err
	}
	return Open(c)
}

// Open lists the globals of the compositor at the other end of c, which a
// test may hold.
func Open(c *net.UnixConn) (*Conn, error) {
	conn := newConn(c)
	conn.registry = conn.NewObject(conn.onRegistry)
	conn.Request(display, 1, conn.registry) // wl_display.get_registry
	if err := conn.Roundtrip(); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func newConn(c *net.UnixConn) *Conn {
	conn := &Conn{c: c, handlers: map[uint32]Handler{}, next: display + 1}
	conn.handlers[display] = conn.onDisplay
	return conn
}

func dial() (*net.UnixConn, error) {
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		runtime = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	var paths []string
	if name := os.Getenv("WAYLAND_DISPLAY"); name != "" {
		if !filepath.IsAbs(name) {
			name = filepath.Join(runtime, name)
		}
		paths = []string{name}
	} else {
		paths, _ = filepath.Glob(filepath.Join(runtime, "wayland-[0-9]*"))
		paths = slices.DeleteFunc(paths, func(p string) bool { return strings.HasSuffix(p, ".lock") })
		slices.Sort(paths)
	}
	err := fmt.Errorf("wayland: no compositor socket in %s", runtime)
	for _, p := range paths {
		var c *net.UnixConn
		if c, err = net.DialUnix("unix", nil, &net.UnixAddr{Name: p, Net: "unix"}); err == nil {
			return c, nil
		}
	}
	return nil, fmt.Errorf("wayland: connecting to the compositor: %w", err)
}

// Close closes the connection, which destroys every object on it.
func (c *Conn) Close() error { return c.c.Close() }

// Globals returns the interfaces the compositor offered.
func (c *Conn) Globals() []Global {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.globals)
}

// Find returns the global offering iface, or false.
func (c *Conn) Find(iface string) (Global, bool) {
	for _, g := range c.Globals() {
		if g.Interface == iface {
			return g, true
		}
	}
	return Global{}, false
}

// Bind binds global g at the lower of its version and max, returning the new
// object and its version.
func (c *Conn) Bind(g Global, max uint32, h Handler) (id, version uint32) {
	version = min(g.Version, max)
	id = c.NewObject(h)
	c.Request(c.registry, 0, g.Name, g.Interface, version, id) // wl_registry.bind
	return id, version
}

// NewObject returns the ID of a new object whose events go to h, which may be
// nil, for a request to create.
func (c *Conn) NewObject(h Handler) uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := c.next
	c.next++
	if h == nil {
		h = func(*Event) {}
	}
	c.handlers[id] = h
	return id
}

// Handle sets the handler of an object the compositor created by an event.
func (c *Conn) Handle(id uint32, h Handler) {
	c.mu.Lock()
	c.handlers[id] = h
	c.mu.Unlock()
}

// Request sends request opcode of object id with args: uint32 for uints,
// objects and new IDs, int32, Fixed, string, []byte for arrays and FD.
func (c *Conn) Request(id uint32, opcode uint16, args ...any) error {
	msg := make([]byte, 8, 64)
	var fds []int
	for _, a := range args {
		switch a := a.(type) {
		case uint32:
			msg = binary.NativeEndian.AppendUint32(msg, a)
		case int32:
			msg = binary.NativeEndian.AppendUint32(msg, uint32(a))
		case int:
			msg = binary.NativeEndian.AppendUint32(msg, uint32(int32(a)))
		case Fixed:
			msg = binary.NativeEndian.AppendUint32(msg, uint32(int32(math.Round(float64(a)*256))))
		case string:
			msg = appendBytes(msg, append([]byte(a), 0))
		case []byte:
			msg = appendBytes(msg, a)
		case FD:
			fds = append(fds, int(a))
		default:
			panic(fmt.Sprintf("wayland: argument of type %T", a))
		}
	}
	binary.NativeEndian.PutUint32(msg[0:], id)
	binary.NativeEndian.PutUint32(msg[4:], uint32(len(msg))<<16|uint32(opcode))
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.failed(); err != nil {
		return err
	}
	if _, _, err := c.c.WriteMsgUnix(msg, oob, nil); err != nil {
		return c.fail(fmt.Errorf("wayland: %w", err))
	}
	return nil
}

func appendBytes(msg, b []byte) []byte {
	msg = binary.NativeEndian.AppendUint32(msg, uint32(len(b)))
	msg = append(msg, b...)
	for len(msg)%4 != 0 {
		msg = append(msg, 0)
	}
	return msg
}

func (c *Conn) failed() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Conn) fail(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
	}
	return c.err
}

// Sync calls done from the goroutine dispatching once the compositor has
// handled every request sent before it.
func (c *Conn) Sync(done func()) error {
	cb := c.NewObject(func(*Event) { done() })
	return c.Request(display, 0, cb) // wl_display.sync
}

// Roundtrip dispatches events until the compositor has handled every request
// sent before it.
func (c *Conn) Roundtrip() error {
	done := false
	if err := c.Sync(func() { done = true }); err != nil {
		return err
	}
	for !done {
		if err := c.Dispatch(); err != nil {
			return err
		}
	}
	return nil
}

// Dispatch reads and handles one event, waiting for it.
func (c *Conn) Dispatch() error {
	for len(c.in) < 8 || len(c.in) < int(binary.NativeEndian.Uint32(c.in[4:])>>16) {
		if err := c.read(); err != nil {
			return err
		}
	}
	id := binary.NativeEndian.Uint32(c.in)
	word := binary.NativeEndian.Uint32(c.in[4:])
	size := int(word >> 16)
	if size < 8 {
		return c.fail(fmt.Errorf("wayland: an event of %d bytes", size))
	}
	e := &Event{Opcode: uint16(word), data: c.in[8:size], conn: c}
	c.in = c.in[size:]
	c.mu.Lock()
	h := c.handlers[id]
	c.mu.Unlock()
	if h != nil {
		h(e)
	}
	if e.err != nil {
		return c.fail(e.err)
	}
	return c.failed()
}

func (c *Conn) read() error {
	if err := c.failed(); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	oob := make([]byte, syscall.CmsgSpace(28*4))
	n, oobn, _, _, err := c.c.ReadMsgUnix(buf, oob)
	if oobn > 0 {
		if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
			for _, m := range msgs {
				if fds, err := syscall.ParseUnixRights(&m); err == nil {
					c.fds = append(c.fds, fds...)
				}
			}
		}
	}
	if n == 0 && err == nil {
		err = errors.New("the compositor closed the connection")
	}
	if err != nil {
		return c.fail(fmt.Errorf("wayland: %w", err))
	}
	c.in = append(c.in, buf[:n]...)
	return nil
}

func (c *Conn) onDisplay(e *Event) {
	switch e.Opcode {
	case 0: // error
		obj, code, msg := e.Uint(), e.Uint(), e.String()
		e.err = fmt.Errorf("wayland: the compositor failed object %d with error %d: %s", obj, code, msg)
	case 1: // delete_id
		id := e.Uint()
		c.mu.Lock()
		delete(c.handlers, id)
		c.mu.Unlock()
	}
}

// OnGlobal has h hear the globals the compositor adds or removes from now
// on, on the goroutine that dispatches events.
func (c *Conn) OnGlobal(h func(g Global, added bool)) {
	c.mu.Lock()
	c.onGlobal = h
	c.mu.Unlock()
}

func (c *Conn) onRegistry(e *Event) {
	switch e.Opcode {
	case 0: // global
		g := Global{Name: e.Uint(), Interface: e.String(), Version: e.Uint()}
		c.mu.Lock()
		c.globals = append(c.globals, g)
		h := c.onGlobal
		c.mu.Unlock()
		if h != nil {
			h(g, true)
		}
	case 1: // global_remove
		name := e.Uint()
		c.mu.Lock()
		var gone []Global
		c.globals = slices.DeleteFunc(c.globals, func(g Global) bool {
			if g.Name == name {
				gone = append(gone, g)
			}
			return g.Name == name
		})
		h := c.onGlobal
		c.mu.Unlock()
		for _, g := range gone {
			if h != nil {
				h(g, false)
			}
		}
	}
}

// Event is an event's arguments, read in order.
type Event struct {
	Opcode uint16
	data   []byte
	conn   *Conn
	err    error
}

func (e *Event) word() uint32 {
	if len(e.data) < 4 {
		e.err = errors.New("wayland: an event shorter than its arguments")
		return 0
	}
	v := binary.NativeEndian.Uint32(e.data)
	e.data = e.data[4:]
	return v
}

// Uint reads a uint, an object or a new ID.
func (e *Event) Uint() uint32 { return e.word() }

// Int reads an int.
func (e *Event) Int() int32 { return int32(e.word()) }

// Fixed reads a fixed-point number.
func (e *Event) Fixed() float64 { return float64(int32(e.word())) / 256 }

// Bytes reads an array.
func (e *Event) Bytes() []byte {
	n := int(e.word())
	padded := (n + 3) &^ 3
	if padded > len(e.data) {
		e.err = errors.New("wayland: an event shorter than its arguments")
		return nil
	}
	b := e.data[:n]
	e.data = e.data[padded:]
	return b
}

// String reads a string.
func (e *Event) String() string {
	b := e.Bytes()
	if len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return string(b)
}

// FD reads a file descriptor, which the handler then owns.
func (e *Event) FD() int {
	c := e.conn
	if len(c.fds) == 0 {
		e.err = errors.New("wayland: an event's file descriptor is missing")
		return -1
	}
	fd := c.fds[0]
	c.fds = c.fds[1:]
	return fd
}

// Output is an output's name and its position in the compositor's layout.
type Output struct {
	Name string
	X, Y int
}

// Primary returns the index of the output the server shows and follows, or
// -1 without outputs: the one at the layout's top left, the origin when an
// output is there, so it stays the same across processes.
func Primary(outputs []Output) int {
	best := -1
	for i, o := range outputs {
		if best < 0 {
			best = i
			continue
		}
		b := outputs[best]
		if o.Y < b.Y || o.Y == b.Y && (o.X < b.X || o.X == b.X && o.Name < b.Name) {
			best = i
		}
	}
	return best
}

// SharedFile returns an unlinked file holding data, for a request that
// passes the compositor a file descriptor of it.
func SharedFile(data []byte) (*os.File, error) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	f, err := os.CreateTemp(dir, "nsgo-remote-*")
	if err != nil {
		return nil, fmt.Errorf("wayland: %w", err)
	}
	os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return nil, fmt.Errorf("wayland: %w", err)
	}
	return f, nil
}

// ReadShared reads size bytes of the file fd the compositor passed, and
// closes it. The compositor may share one file with every client, so it is
// mapped privately rather than read from its offset.
func ReadShared(fd int, size uint32) ([]byte, error) {
	defer syscall.Close(fd)
	if size == 0 {
		return nil, nil
	}
	m, err := syscall.Mmap(fd, 0, int(size), syscall.PROT_READ, syscall.MAP_PRIVATE)
	if err != nil {
		return nil, fmt.Errorf("wayland: mapping a shared file: %w", err)
	}
	defer syscall.Munmap(m)
	return slices.Clone(m), nil
}
