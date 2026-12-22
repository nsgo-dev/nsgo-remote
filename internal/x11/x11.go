//go:build linux

// Package x11 is an X11 client on the wire protocol, in Go without Xlib or
// XCB, for the Linux backends that serve an X11 desktop: the core requests
// they need and those of MIT-SHM, DAMAGE, XFIXES, XTEST and RANDR.
package x11

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
)

// Core requests, by opcode.
const (
	opCreateWindow           = 1
	opChangeWindowAttributes = 2
	opDestroyWindow          = 4
	opGetGeometry            = 14
	opInternAtom             = 16
	opGetAtomName            = 17
	opChangeProperty         = 18
	opDeleteProperty         = 19
	opGetProperty            = 20
	opSetSelectionOwner      = 22
	opGetSelectionOwner      = 23
	opConvertSelection       = 24
	opSendEvent              = 25
	opGrabServer             = 36
	opUngrabServer           = 37
	opQueryPointer           = 38
	opGetInputFocus          = 43
	opGetImage               = 73
	opQueryExtension         = 98
	opChangeKeyboardMapping  = 100
	opGetKeyboardMapping     = 101
)

// Core events, by code.
const (
	ConfigureNotify  = 22
	PropertyNotify   = 28
	SelectionClear   = 29
	SelectionRequest = 30
	SelectionNotify  = 31
	MappingNotify    = 34
	GenericEvent     = 35
)

// Predefined atoms.
const (
	AtomNone            = 0
	AtomPrimary         = 1
	AtomAtom            = 4
	AtomCardinal        = 6
	AtomInteger         = 19
	AtomResourceManager = 23
	AtomString          = 31
	AtomWindow          = 33
)

// Event masks and window attributes.
const (
	PropertyChangeMask  = 1 << 22
	StructureNotifyMask = 1 << 17

	cwOverrideRedirect = 1 << 9
	cwEventMask        = 1 << 11
)

// PropertyNewValue and PropertyDelete are a PropertyNotify's states.
const (
	PropertyNewValue = 0
	PropertyDelete   = 1
)

// Error is an error the server sent for a request.
type Error struct {
	Code         byte
	Major, Minor byte
	Value        uint32
}

func (e *Error) Error() string {
	name := errorNames[e.Code]
	if name == "" {
		name = "error " + strconv.Itoa(int(e.Code))
	}
	return fmt.Sprintf("x11: %s for request %d.%d (value %#x)", name, e.Major, e.Minor, e.Value)
}

var errorNames = map[byte]string{
	1: "BadRequest", 2: "BadValue", 3: "BadWindow", 4: "BadPixmap", 5: "BadAtom",
	6: "BadCursor", 7: "BadFont", 8: "BadMatch", 9: "BadDrawable", 10: "BadAccess",
	11: "BadAlloc", 12: "BadColor", 13: "BadGC", 14: "BadIDChoice", 15: "BadName",
	16: "BadLength", 17: "BadImplementation",
}

// ErrClosed reports a request on a closed connection.
var ErrClosed = errors.New("x11: the connection closed")

// Event is an event the server sent: Type without the bit marking one
// another client sent, and its 32 bytes, more for a generic event.
type Event struct {
	Type byte
	Data []byte
}

// Uint8, Uint16 and Uint32 read the event's fields at an offset.
func (e Event) Uint8(off int) byte    { return e.Data[off] }
func (e Event) Uint16(off int) uint16 { return binary.LittleEndian.Uint16(e.Data[off:]) }
func (e Event) Uint32(off int) uint32 { return binary.LittleEndian.Uint32(e.Data[off:]) }

// Format is a pixmap format: the bits a pixel of a depth takes.
type Format struct{ Depth, BitsPerPixel, ScanlinePad byte }

// Visual is a visual's ID and its masks of each color.
type Visual struct {
	ID                           uint32
	Class                        byte
	RedMask, GreenMask, BlueMask uint32
}

// Screen is a screen as the connection's setup describes it.
type Screen struct {
	Root              uint32
	Width, Height     int
	WidthMM, HeightMM int
	RootDepth         byte
	RootVisual        Visual
}

// Setup is what the server reported as the connection opened.
type Setup struct {
	Vendor                 string
	ImageByteOrder         byte // 0 for LSBFirst
	MinKeycode, MaxKeycode byte
	Formats                []Format
	Screens                []Screen
}

// Extension is an extension's opcode and its first event and error codes.
type Extension struct {
	Present    bool
	Major      byte
	FirstEvent byte
	FirstError byte
}

// Conn is a connection to an X server. Requests may come from any
// goroutine. A goroutine of the connection reads replies and events, and
// calls the event handler, which must not wait for a reply.
type Conn struct {
	c     net.Conn
	setup Setup
	// Screen is the connection's screen.
	Screen Screen

	idBase, idMask, idNext uint32

	wmu sync.Mutex
	// seq is the sequence number of the last request sent, and replied that
	// of the last one sent that has a reply.
	seq, replied uint64
	// maxLen is the longest request in bytes, and bigReq whether
	// BIG-REQUESTS lengthens it.
	maxLen int
	bigReq bool

	mu      sync.Mutex
	pending []*cookie
	// seen is the sequence number of the last reply, error or event read.
	seen    uint64
	err     error
	handler func(Event)
	onError func(*Error)
	exts    map[string]Extension
	inited  map[string]bool
	atoms   map[string]uint32
	done    chan struct{}
}

type cookie struct {
	seq   uint64
	reply bool
	ch    chan result
}

type result struct {
	data []byte
	err  error
}

// Connect connects to the display DISPLAY names, on its Unix socket: a
// local display such as :0 or unix:0.0, never one on another host.
func Connect() (*Conn, error) {
	return ConnectTo(os.Getenv("DISPLAY"))
}

// ConnectTo connects to display, a local display name such as :1.
func ConnectTo(display string) (*Conn, error) {
	number, screen, err := parseDisplay(display)
	if err != nil {
		return nil, err
	}
	path := "/tmp/.X11-unix/X" + number
	var c net.Conn
	for _, p := range []string{path, "@" + path} {
		if c, err = net.Dial("unix", p); err == nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("x11: connecting to display %s: %w", display, err)
	}
	name, data := cookieFor(number)
	conn, err := Open(c, name, data)
	if err != nil {
		return nil, err
	}
	if screen >= len(conn.setup.Screens) {
		conn.Close()
		return nil, fmt.Errorf("x11: display %s has no screen %d", display, screen)
	}
	conn.Screen = conn.setup.Screens[screen]
	return conn, nil
}

// parseDisplay returns the display number and screen of a local display
// name.
func parseDisplay(display string) (number string, screen int, err error) {
	if display == "" {
		return "", 0, errors.New("x11: DISPLAY is not set")
	}
	host, rest, ok := strings.Cut(display, ":")
	if !ok || strings.HasPrefix(rest, ":") {
		return "", 0, fmt.Errorf("x11: display %q is not a display name", display)
	}
	if host != "" && host != "unix" {
		return "", 0, fmt.Errorf("x11: display %q is on another host; only local displays are served", display)
	}
	number, s, hasScreen := strings.Cut(rest, ".")
	if _, err := strconv.Atoi(number); err != nil {
		return "", 0, fmt.Errorf("x11: display %q has no number", display)
	}
	if hasScreen {
		if screen, err = strconv.Atoi(s); err != nil || screen < 0 {
			return "", 0, fmt.Errorf("x11: display %q has a bad screen", display)
		}
	}
	return number, screen, nil
}

// Open sets up a connection to the X server at the other end of c, which a
// test may hold, authorizing with the protocol name and data given; its
// screen is the first.
func Open(c net.Conn, authName string, authData []byte) (*Conn, error) {
	conn := &Conn{c: c, exts: map[string]Extension{}, inited: map[string]bool{}, atoms: map[string]uint32{}, done: make(chan struct{})}
	if err := conn.handshake(authName, authData); err != nil {
		c.Close()
		return nil, err
	}
	conn.Screen = conn.setup.Screens[0]
	go conn.read()
	if ext, err := conn.Extension("BIG-REQUESTS"); err == nil && ext.Present {
		if r, err := conn.Call(ext.Major, 0, nil); err == nil && len(r) >= 12 {
			conn.wmu.Lock()
			conn.maxLen, conn.bigReq = int(binary.LittleEndian.Uint32(r[8:]))*4, true
			conn.wmu.Unlock()
		}
	}
	return conn, nil
}

func (c *Conn) handshake(authName string, authData []byte) error {
	req := []byte{'l', 0}
	req = le16(req, 11)
	req = le16(req, 0)
	req = le16(req, uint16(len(authName)))
	req = le16(req, uint16(len(authData)))
	req = append(req, 0, 0)
	req = pad(append(req, authName...))
	req = pad(append(req, authData...))
	if _, err := c.c.Write(req); err != nil {
		return fmt.Errorf("x11: %w", err)
	}
	head := make([]byte, 8)
	if _, err := io.ReadFull(c.c, head); err != nil {
		return fmt.Errorf("x11: reading the setup: %w", err)
	}
	body := make([]byte, int(binary.LittleEndian.Uint16(head[6:]))*4)
	if _, err := io.ReadFull(c.c, body); err != nil {
		return fmt.Errorf("x11: reading the setup: %w", err)
	}
	switch head[0] {
	case 1:
	case 0:
		n := min(int(head[1]), len(body))
		return fmt.Errorf("x11: the server refused the connection: %s", strings.TrimSpace(string(body[:n])))
	default:
		return errors.New("x11: the server asks for more authentication than a cookie")
	}
	return c.parseSetup(body)
}

func (c *Conn) parseSetup(b []byte) error {
	bad := errors.New("x11: the setup is malformed")
	if len(b) < 32 {
		return bad
	}
	u16 := func(o int) int { return int(binary.LittleEndian.Uint16(b[o:])) }
	u32 := func(o int) uint32 { return binary.LittleEndian.Uint32(b[o:]) }
	c.idBase, c.idMask = u32(4), u32(8)
	vendorLen := u16(16)
	c.maxLen = u16(18) * 4
	screens, formats := int(b[20]), int(b[21])
	s := &c.setup
	s.ImageByteOrder = b[22]
	s.MinKeycode, s.MaxKeycode = b[26], b[27]
	o := 32
	if o+vendorLen > len(b) {
		return bad
	}
	s.Vendor = string(b[o : o+vendorLen])
	o += (vendorLen + 3) &^ 3
	for range formats {
		if o+8 > len(b) {
			return bad
		}
		s.Formats = append(s.Formats, Format{b[o], b[o+1], b[o+2]})
		o += 8
	}
	for range screens {
		if o+40 > len(b) {
			return bad
		}
		sc := Screen{
			Root: u32(o), Width: u16(o + 20), Height: u16(o + 22),
			WidthMM: u16(o + 24), HeightMM: u16(o + 26), RootDepth: b[o+38],
		}
		visual := u32(o + 32)
		depths := int(b[o+39])
		o += 40
		for range depths {
			if o+8 > len(b) {
				return bad
			}
			visuals := u16(o + 2)
			o += 8
			for range visuals {
				if o+24 > len(b) {
					return bad
				}
				if u32(o) == visual {
					sc.RootVisual = Visual{ID: visual, Class: b[o+4], RedMask: u32(o + 8), GreenMask: u32(o + 12), BlueMask: u32(o + 16)}
				}
				o += 24
			}
		}
		s.Screens = append(s.Screens, sc)
	}
	if len(s.Screens) == 0 {
		return errors.New("x11: the server has no screen")
	}
	return nil
}

// Setup returns what the server reported as the connection opened.
func (c *Conn) Setup() Setup { return c.setup }

// BitsPerPixel returns the bits a pixel of depth takes in an image, or 0.
func (c *Conn) BitsPerPixel(depth byte) int {
	for _, f := range c.setup.Formats {
		if f.Depth == depth {
			return int(f.BitsPerPixel)
		}
	}
	return 0
}

// Close closes the connection, which frees every resource made on it.
func (c *Conn) Close() error { return c.c.Close() }

// Done is closed once the connection fails or closes.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err returns why the connection ended, or nil while it lasts.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// OnEvent sets the handler of events, which the connection's goroutine
// calls in order. It must not wait for a reply.
func (c *Conn) OnEvent(h func(Event)) {
	c.mu.Lock()
	c.handler = h
	c.mu.Unlock()
}

// OnError sets the handler of errors for requests sent without waiting for
// them, which the connection's goroutine calls.
func (c *Conn) OnError(h func(*Error)) {
	c.mu.Lock()
	c.onError = h
	c.mu.Unlock()
}

// NewID returns a new resource ID.
func (c *Conn) NewID() uint32 {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.idNext += c.idMask & -c.idMask
	return c.idBase | c.idNext&c.idMask
}

// Send sends a request without waiting: major is its opcode, minor the
// second byte, the extension's request or the core request's data byte.
func (c *Conn) Send(major, minor byte, body []byte) error {
	_, err := c.send(major, minor, body, nil)
	return err
}

// Call sends a request and waits for its reply, which it returns whole.
func (c *Conn) Call(major, minor byte, body []byte) ([]byte, error) {
	ch := make(chan result, 1)
	if _, err := c.send(major, minor, body, &cookie{reply: true, ch: ch}); err != nil {
		return nil, err
	}
	r := <-ch
	return r.data, r.err
}

// Check sends a request with no reply and waits for the server to have
// processed it, returning the error it caused.
func (c *Conn) Check(major, minor byte, body []byte) error {
	ch := make(chan result, 1)
	if _, err := c.send(major, minor, body, &cookie{ch: ch}); err != nil {
		return err
	}
	if err := c.Sync(); err != nil {
		return err
	}
	return (<-ch).err
}

// Sync waits for the server to process every request sent before.
func (c *Conn) Sync() error {
	_, err := c.Call(opGetInputFocus, 0, nil)
	return err
}

func (c *Conn) send(major, minor byte, body []byte, ck *cookie) (uint64, error) {
	n := 4 + len(body)
	n = (n + 3) &^ 3
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if n > c.maxLen {
		return 0, fmt.Errorf("x11: a request of %d bytes is over the server's %d", n, c.maxLen)
	}
	// A reply now and then keeps sequence numbers, of which events and
	// errors carry only the low 16 bits, from wrapping unseen.
	if c.seq-c.replied > 0xF000 {
		if _, err := c.write(opGetInputFocus, 0, nil, &cookie{reply: true, ch: make(chan result, 1)}); err != nil {
			return 0, err
		}
	}
	return c.write(major, minor, body, ck)
}

// write writes a request; c.wmu is held.
func (c *Conn) write(major, minor byte, body []byte, ck *cookie) (uint64, error) {
	n := (4 + len(body) + 3) &^ 3
	var msg []byte
	if n/4 > 0xFFFF {
		msg = make([]byte, 8, n+4)
		binary.LittleEndian.PutUint32(msg[4:], uint32(n/4+1))
	} else {
		msg = make([]byte, 4, n)
		binary.LittleEndian.PutUint16(msg[2:], uint16(n/4))
	}
	msg[0], msg[1] = major, minor
	msg = pad(append(msg, body...))
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return 0, err
	}
	c.seq++
	seq := c.seq
	if ck != nil {
		ck.seq = seq
		c.pending = append(c.pending, ck)
		if ck.reply {
			c.replied = seq
		}
	}
	c.mu.Unlock()
	if _, err := c.c.Write(msg); err != nil {
		c.fail(fmt.Errorf("x11: %w", err))
		return 0, c.Err()
	}
	return seq, nil
}

// fail ends the connection with err, answering every request waiting.
func (c *Conn) fail(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = err
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	for _, ck := range pending {
		ck.ch <- result{err: err}
	}
	c.c.Close()
	close(c.done)
}

func (c *Conn) read() {
	head := make([]byte, 32)
	for {
		if _, err := io.ReadFull(c.c, head); err != nil {
			if errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) {
				err = ErrClosed
			}
			c.fail(err)
			return
		}
		msg := head
		if head[0] == 1 || head[0]&0x7F == GenericEvent {
			extra := int(binary.LittleEndian.Uint32(head[4:])) * 4
			msg = make([]byte, 32+extra)
			copy(msg, head)
			if _, err := io.ReadFull(c.c, msg[32:]); err != nil {
				c.fail(fmt.Errorf("x11: %w", err))
				return
			}
		} else {
			msg = append([]byte(nil), head...)
		}
		seq := c.widen(binary.LittleEndian.Uint16(msg[2:]))
		switch msg[0] {
		case 0:
			e := &Error{Code: msg[1], Value: binary.LittleEndian.Uint32(msg[4:]), Minor: msg[8], Major: msg[10]}
			if !c.resolve(seq, result{err: e}) {
				c.mu.Lock()
				h := c.onError
				c.mu.Unlock()
				if h != nil {
					h(e)
				}
			}
		case 1:
			c.resolve(seq, result{data: msg})
		default:
			c.settle(seq)
			c.mu.Lock()
			h := c.handler
			c.mu.Unlock()
			if h != nil {
				h(Event{Type: msg[0] & 0x7F, Data: msg})
			}
		}
	}
}

// widen returns the full sequence number of a response's low 16 bits.
func (c *Conn) widen(low uint16) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	full := c.seen&^0xFFFF | uint64(low)
	if full < c.seen {
		full += 0x10000
	}
	c.seen = full
	return full
}

// resolve answers the request seq with r, and those before it that have
// no reply with success, reporting whether a request was waiting for r.
func (c *Conn) resolve(seq uint64, r result) bool {
	c.mu.Lock()
	var done []*cookie
	found := false
	for len(c.pending) > 0 && c.pending[0].seq <= seq {
		ck := c.pending[0]
		c.pending = c.pending[1:]
		switch {
		case ck.seq == seq:
			found = true
			ck.ch <- r
		case ck.reply:
			ck.ch <- result{err: errors.New("x11: a request's reply is missing")}
		default:
			done = append(done, ck)
		}
	}
	c.mu.Unlock()
	for _, ck := range done {
		ck.ch <- result{}
	}
	return found
}

// settle answers the requests up to seq that have no reply, which an event
// shows the server processed.
func (c *Conn) settle(seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.pending) > 0 && c.pending[0].seq <= seq && !c.pending[0].reply {
		c.pending[0].ch <- result{}
		c.pending = c.pending[1:]
	}
}

// Extension returns what the server reports of the extension name.
func (c *Conn) Extension(name string) (Extension, error) {
	c.mu.Lock()
	ext, ok := c.exts[name]
	c.mu.Unlock()
	if ok {
		return ext, nil
	}
	b := le16(nil, uint16(len(name)))
	b = append(b, 0, 0)
	b = append(b, name...)
	r, err := c.Call(opQueryExtension, 0, b)
	if err != nil {
		return Extension{}, err
	}
	ext = Extension{Present: r[8] != 0, Major: r[9], FirstEvent: r[10], FirstError: r[11]}
	c.mu.Lock()
	c.exts[name] = ext
	c.mu.Unlock()
	return ext, nil
}

// Need returns the extension name, failing when the server lacks it.
func (c *Conn) Need(name string) (Extension, error) {
	ext, err := c.Extension(name)
	if err == nil && !ext.Present {
		err = fmt.Errorf("x11: the server lacks the %s extension", name)
	}
	return ext, err
}

// Atom returns the atom named name, interning it.
func (c *Conn) Atom(name string) (uint32, error) {
	c.mu.Lock()
	a, ok := c.atoms[name]
	c.mu.Unlock()
	if ok {
		return a, nil
	}
	b := le16(nil, uint16(len(name)))
	b = append(b, 0, 0)
	b = append(b, name...)
	r, err := c.Call(opInternAtom, 0, b)
	if err != nil {
		return 0, err
	}
	a = binary.LittleEndian.Uint32(r[8:])
	c.mu.Lock()
	c.atoms[name] = a
	c.mu.Unlock()
	return a, nil
}

// AtomName returns the name of atom a.
func (c *Conn) AtomName(a uint32) (string, error) {
	r, err := c.Call(opGetAtomName, 0, le32(nil, a))
	if err != nil {
		return "", err
	}
	n := int(binary.LittleEndian.Uint16(r[8:]))
	if 32+n > len(r) {
		return "", errors.New("x11: an atom's name is malformed")
	}
	return string(r[32 : 32+n]), nil
}

// MaxRequest returns the longest request in bytes.
func (c *Conn) MaxRequest() int {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.maxLen
}

func le16(b []byte, v uint16) []byte { return binary.LittleEndian.AppendUint16(b, v) }
func le32(b []byte, v uint32) []byte { return binary.LittleEndian.AppendUint32(b, v) }

// pad pads b to a multiple of 4 bytes.
func pad(b []byte) []byte {
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

// Body builds a request's body from fields: uint8, bool, uint16, int16, uint32,
// int32, []byte padded, []uint32 and string padded.
func Body(fields ...any) []byte {
	var b []byte
	for _, f := range fields {
		switch v := f.(type) {
		case uint8:
			b = append(b, v)
		case bool:
			if v {
				b = append(b, 1)
			} else {
				b = append(b, 0)
			}
		case uint16:
			b = le16(b, v)
		case int16:
			b = le16(b, uint16(v))
		case uint32:
			b = le32(b, v)
		case int32:
			b = le32(b, uint32(v))
		case []uint32:
			for _, x := range v {
				b = le32(b, x)
			}
		case []byte:
			b = pad(append(b, v...))
		case string:
			b = pad(append(b, v...))
		default:
			panic(fmt.Sprintf("x11: a request field of type %T", f))
		}
	}
	return b
}
