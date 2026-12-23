//go:build linux

// Package x11test is a fake X server over socket pairs, for headless tests
// of the X11 backends: the core requests they send and those of MIT-SHM,
// DAMAGE, XFIXES, XTEST, RANDR and BIG-REQUESTS, with one screen.
package x11test

import (
	"encoding/binary"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/internal/x11"
)

// The screen's root window and visual.
const (
	Root   = 0x100
	visual = 0x21
)

// Extensions' opcodes and first events.
const (
	shmMajor    = 130
	damageMajor = 131
	fixesMajor  = 132
	xtestMajor  = 133
	randrMajor  = 134
	bigMajor    = 135

	DamageEvent = 90
	FixesEvent  = 91
	RandREvent  = 93
)

// Keyboard mapping's shape.
const (
	MinKeycode = 8
	MaxKeycode = 255
	PerCode    = 4
)

// Input is an event XTEST faked.
type Input struct {
	Type, Detail byte
	X, Y         int
}

// Cursor is the cursor's image in ARGB pixels, premultiplied.
type Cursor struct {
	Width, Height, HotX, HotY int
	Pixels                    []uint32
}

// Mode is a RANDR mode.
type Mode struct {
	ID                    uint32
	Width, Height         int
	Clock, HTotal, VTotal int
}

// Output is a RANDR output with its CRTC.
type Output struct {
	ID    uint32
	Name  string
	Modes []uint32
	Crtc  uint32
	// The CRTC's place and mode, 0 when off.
	X, Y int
	Mode uint32
}

// Server is a fake X server. Its fields may change between tests' steps
// under Lock.
type Server struct {
	t testing.TB

	mu sync.Mutex
	// Width and Height are the screen's size.
	Width, Height int
	// NoSHM makes MIT-SHM fail to attach, as over another IPC namespace.
	NoSHM bool
	// NoRandR leaves RANDR out.
	NoRandR bool
	// Frame changes what Pixel draws.
	Frame byte
	// Inputs are the events XTEST faked, in order.
	Inputs []Input
	// PointerX and PointerY are where the pointer is.
	PointerX, PointerY int
	// Keymap holds PerCode keysyms for each key code from MinKeycode.
	Keymap  [][PerCode]uint32
	Outputs []*Output
	Modes   []Mode
	Primary uint32

	typed        []uint32
	cursor       Cursor
	cursorSerial uint32
	configTime   uint32
	time         uint32
	clients      []*client
	atoms        map[string]uint32
	names        map[uint32]string
	windows      map[uint32]*window
	owners       map[uint32]owner
	damages      map[uint32]*damage
	segs         map[uint32][]byte
}

type client struct {
	s     *Server
	c     net.Conn
	index int
	wmu   sync.Mutex
	seq   uint16
	// Masks.
	cursorInput bool
	randrMask   uint16
	selInput    map[uint32]uint32
	closed      bool
}

type window struct {
	creator *client
	masks   map[*client]uint32
	props   map[uint32]property
}

type property struct {
	typ    uint32
	format byte
	data   []byte
}

type owner struct {
	window uint32
	c      *client
}

type damage struct {
	c        *client
	nonEmpty bool
}

// New returns a fake server with a 1920×1080 screen on one output, which
// also offers 1280×720 and 2560×1440.
func New(t testing.TB) *Server {
	s := &Server{
		t: t, Width: 1920, Height: 1080,
		atoms: map[string]uint32{}, names: map[uint32]string{},
		windows: map[uint32]*window{}, owners: map[uint32]owner{},
		damages: map[uint32]*damage{}, segs: map[uint32][]byte{},
		configTime: 1, time: 1000,
		Modes: []Mode{
			{ID: 0x50, Width: 1920, Height: 1080, Clock: 148500000, HTotal: 2200, VTotal: 1125},
			{ID: 0x51, Width: 1280, Height: 720, Clock: 74250000, HTotal: 1650, VTotal: 750},
			{ID: 0x52, Width: 2560, Height: 1440, Clock: 241500000, HTotal: 2720, VTotal: 1481},
		},
		cursor: Cursor{Width: 2, Height: 2, HotX: 1, HotY: 1, Pixels: []uint32{0xFF000000, 0xFFFFFFFF, 0, 0x80800000}},
	}
	s.Outputs = []*Output{{ID: 0x40, Name: "DP-1", Modes: []uint32{0x50, 0x51, 0x52}, Crtc: 0x30, Mode: 0x50}}
	for _, name := range []string{"PRIMARY", "SECONDARY", "ARC", "ATOM"} {
		s.intern(name)
	}
	s.Keymap = make([][PerCode]uint32, MaxKeycode-MinKeycode+1)
	for code := 9; code < 140; code++ {
		s.Keymap[code-MinKeycode] = [PerCode]uint32{uint32(0x1000 + code), uint32(0x2000 + code)}
	}
	t.Cleanup(s.close)
	return s
}

func (s *Server) close() {
	s.mu.Lock()
	clients := slices.Clone(s.clients)
	s.mu.Unlock()
	for _, c := range clients {
		c.c.Close()
	}
}

// Lock and Unlock guard the server's fields.
func (s *Server) Lock()   { s.mu.Lock() }
func (s *Server) Unlock() { s.mu.Unlock() }

// Connect returns a new client's connection to the server.
func (s *Server) Connect() (*x11.Conn, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, err
	}
	conn := func(fd int) net.Conn {
		f := os.NewFile(uintptr(fd), "socket")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			s.t.Fatal(err)
		}
		return c
	}
	cl, sv := conn(fds[0]), conn(fds[1])
	s.mu.Lock()
	c := &client{s: s, c: sv, index: len(s.clients) + 1, selInput: map[uint32]uint32{}}
	s.clients = append(s.clients, c)
	s.mu.Unlock()
	go c.serve()
	return x11.Open(cl, "", nil)
}

// Pixel returns the ARGB pixel the screen shows at x, y.
func (s *Server) Pixel(x, y int) uint32 {
	return 0xFF000000 | uint32(x&0xFF)<<16 | uint32(y&0xFF)<<8 | uint32(s.Frame)
}

// Damage reports a change of the screen to every damage tracking it.
func (s *Server) Damage() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Frame++
	for id, d := range s.damages {
		if d.nonEmpty {
			continue
		}
		d.nonEmpty = true
		d.c.event(DamageEvent, x11.DamageReportNonEmpty, x11.Body(uint32(Root), id, s.tick(),
			int16(0), int16(0), uint16(s.Width), uint16(s.Height), int16(0), int16(0), uint16(s.Width), uint16(s.Height)))
	}
}

// SetCursor changes the cursor's image.
func (s *Server) SetCursor(c Cursor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursor = c
	s.cursorSerial++
	for _, cl := range s.clients {
		if cl.cursorInput {
			cl.event(FixesEvent+1, 0, x11.Body(uint32(Root), s.cursorSerial, s.tick(), uint32(0)))
		}
	}
}

// Typed returns the keysyms of the keys pressed, at their first level as
// the keymap had them then.
func (s *Server) Typed() []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.typed)
}

func (s *Server) tick() uint32 {
	s.time += 10
	return s.time
}

func (s *Server) intern(name string) uint32 {
	if a, ok := s.atoms[name]; ok {
		return a
	}
	a := uint32(len(s.atoms) + 1)
	s.atoms[name], s.names[a] = a, name
	return a
}

// output returns the output on crtc.
func (s *Server) output(crtc uint32) *Output {
	for _, o := range s.Outputs {
		if o.Crtc == crtc {
			return o
		}
	}
	return nil
}

func (s *Server) mode(id uint32) (Mode, bool) {
	for _, m := range s.Modes {
		if m.ID == id {
			return m, true
		}
	}
	return Mode{}, false
}

// crtcSize returns the size of o's CRTC, 0 when off.
func (s *Server) crtcSize(o *Output) (int, int) {
	m, ok := s.mode(o.Mode)
	if !ok {
		return 0, 0
	}
	return m.Width, m.Height
}

func (c *client) serve() {
	s := c.s
	head := make([]byte, 12)
	if _, err := io.ReadFull(c.c, head); err != nil {
		return
	}
	n := (int(binary.LittleEndian.Uint16(head[6:]))+3)&^3 + (int(binary.LittleEndian.Uint16(head[8:]))+3)&^3
	if _, err := io.ReadFull(c.c, make([]byte, n)); err != nil {
		return
	}
	c.write(c.setup())
	for {
		h := make([]byte, 4)
		if _, err := io.ReadFull(c.c, h); err != nil {
			break
		}
		length := int(binary.LittleEndian.Uint16(h[2:])) * 4
		skip := 4
		if length == 0 {
			l := make([]byte, 4)
			if _, err := io.ReadFull(c.c, l); err != nil {
				break
			}
			length, skip = int(binary.LittleEndian.Uint32(l))*4, 8
		}
		body := make([]byte, length-skip)
		if _, err := io.ReadFull(c.c, body); err != nil {
			break
		}
		s.mu.Lock()
		c.seq++
		c.request(h[0], h[1], body)
		s.mu.Unlock()
	}
	s.mu.Lock()
	c.closed = true
	for sel, o := range s.owners {
		if o.c == c {
			delete(s.owners, sel)
			s.notifyOwner(sel, 0)
		}
	}
	for id, d := range s.damages {
		if d.c == c {
			delete(s.damages, id)
		}
	}
	s.mu.Unlock()
}

func (c *client) setup() []byte {
	s := c.s
	vendor := "x11test"
	b := x11.Body(uint32(0), uint32(c.index)<<21, uint32(0x1FFFFF), uint32(0),
		uint16(len(vendor)), uint16(0xFFFF), uint8(1), uint8(2), uint8(0), uint8(0), uint8(32), uint8(32),
		uint8(MinKeycode), uint8(MaxKeycode), uint32(0), vendor,
		uint8(24), uint8(32), uint8(32), uint8(0), uint32(0),
		uint8(32), uint8(32), uint8(32), uint8(0), uint32(0),
		uint32(Root), uint32(0x20), uint32(0xFFFFFF), uint32(0), uint32(0),
		uint16(s.Width), uint16(s.Height), uint16(508), uint16(286), uint16(1), uint16(1),
		uint32(visual), uint8(0), uint8(0), uint8(24), uint8(1),
		uint8(24), uint8(0), uint16(1), uint32(0),
		uint32(visual), uint8(4), uint8(8), uint16(256), uint32(0xFF0000), uint32(0xFF00), uint32(0xFF), uint32(0))
	head := x11.Body(uint8(1), uint8(0), uint16(11), uint16(0), uint16(len(b)/4))
	return append(head, b...)
}

func (c *client) write(b []byte) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.c.Write(b)
}

// reply sends a reply whose fields from its eighth byte are body.
func (c *client) reply(data byte, body []byte) {
	for len(body) < 24 {
		body = append(body, 0)
	}
	for len(body)%4 != 0 {
		body = append(body, 0)
	}
	msg := x11.Body(uint8(1), data, c.seq, uint32((len(body)-24)/4))
	c.write(append(msg, body...))
}

func (c *client) fail(code byte, major, minor byte, value uint32) {
	msg := x11.Body(uint8(0), code, c.seq, value, uint16(minor), major, uint8(0))
	c.write(append(msg, make([]byte, 32-len(msg))...))
}

// event sends an event whose fields from its fourth byte are body.
func (c *client) event(typ, detail byte, body []byte) {
	if c.closed {
		return
	}
	msg := x11.Body(typ, detail, c.seq)
	msg = append(msg, body...)
	msg = append(msg, make([]byte, max(0, 32-len(msg)))...)
	c.write(msg[:32])
}

func u16(b []byte, o int) int    { return int(binary.LittleEndian.Uint16(b[o:])) }
func i16(b []byte, o int) int    { return int(int16(binary.LittleEndian.Uint16(b[o:]))) }
func u32(b []byte, o int) uint32 { return binary.LittleEndian.Uint32(b[o:]) }

// request handles a request; s.mu is held.
func (c *client) request(major, data byte, b []byte) {
	s := c.s
	switch major {
	case 1: // CreateWindow
		id, mask := u32(b, 0), u32(b, 24)
		w := &window{creator: c, masks: map[*client]uint32{}, props: map[uint32]property{}}
		vals := b[28:]
		for bit := range 32 {
			if mask&(1<<bit) == 0 {
				continue
			}
			if bit == 11 {
				w.masks[c] = u32(vals, 0)
			}
			vals = vals[4:]
		}
		s.windows[id] = w
	case 2: // ChangeWindowAttributes
		id, mask := u32(b, 0), u32(b, 4)
		if mask&(1<<11) != 0 {
			s.win(id).masks[c] = u32(b, 8)
		}
	case 4: // DestroyWindow
		delete(s.windows, u32(b, 0))
	case 14: // GetGeometry
		c.reply(24, x11.Body(uint32(Root), int16(0), int16(0), uint16(s.Width), uint16(s.Height), uint16(0)))
	case 16: // InternAtom
		c.reply(0, x11.Body(s.intern(string(b[4:4+u16(b, 0)]))))
	case 17: // GetAtomName
		name, ok := s.names[u32(b, 0)]
		if !ok {
			c.fail(5, major, 0, u32(b, 0))
			return
		}
		c.reply(0, x11.Body(uint16(len(name)), make([]byte, 22), name))
	case 18: // ChangeProperty
		id, prop, typ, format, n := u32(b, 0), u32(b, 4), u32(b, 8), b[12], int(u32(b, 16))
		value := b[20 : 20+n*int(format)/8]
		w := s.win(id)
		p := w.props[prop]
		if data == 2 && p.format == format {
			p.data = append(p.data, value...)
		} else {
			p = property{typ: typ, format: format, data: slices.Clone(value)}
		}
		w.props[prop] = p
		s.propertyNotify(id, prop, x11.PropertyNewValue)
	case 19: // DeleteProperty
		id, prop := u32(b, 0), u32(b, 4)
		if _, ok := s.win(id).props[prop]; ok {
			delete(s.win(id).props, prop)
			s.propertyNotify(id, prop, x11.PropertyDelete)
		}
	case 20: // GetProperty
		id, prop, off, length := u32(b, 0), u32(b, 4), int(u32(b, 12))*4, int(u32(b, 16))*4
		p, ok := s.win(id).props[prop]
		if !ok {
			c.reply(0, x11.Body(uint32(0), uint32(0), uint32(0)))
			return
		}
		value := p.data[min(off, len(p.data)):]
		value = value[:min(length, len(value))]
		after := len(p.data) - off - len(value)
		unit := int(max(p.format, 8)) / 8
		c.reply(p.format, x11.Body(p.typ, uint32(after), uint32(len(value)/unit), make([]byte, 12), value))
		if data != 0 && after == 0 {
			delete(s.win(id).props, prop)
			s.propertyNotify(id, prop, x11.PropertyDelete)
		}
	case 22: // SetSelectionOwner
		win, sel := u32(b, 0), u32(b, 4)
		if old, ok := s.owners[sel]; ok && (old.c != c || old.window != win) {
			old.c.event(x11.SelectionClear, 0, x11.Body(s.tick(), old.window, sel))
		}
		if win == 0 {
			delete(s.owners, sel)
		} else {
			s.owners[sel] = owner{window: win, c: c}
		}
		s.notifyOwner(sel, win)
	case 23: // GetSelectionOwner
		c.reply(0, x11.Body(s.owners[u32(b, 0)].window))
	case 24: // ConvertSelection
		requestor, sel, target, prop, at := u32(b, 0), u32(b, 4), u32(b, 8), u32(b, 12), u32(b, 16)
		if o, ok := s.owners[sel]; ok {
			o.c.event(x11.SelectionRequest, 0, x11.Body(at, o.window, requestor, sel, target, prop))
		} else {
			c.event(x11.SelectionNotify, 0, x11.Body(at, requestor, sel, target, uint32(0)))
		}
	case 25: // SendEvent
		dest, ev := u32(b, 0), slices.Clone(b[8:40])
		if w, ok := s.windows[dest]; ok && !w.creator.closed {
			ev[0] |= 0x80
			binary.LittleEndian.PutUint16(ev[2:], w.creator.seq)
			w.creator.write(ev)
		}
	case 36, 37: // GrabServer, UngrabServer
	case 38: // QueryPointer
		c.reply(1, x11.Body(uint32(Root), uint32(0), int16(s.PointerX), int16(s.PointerY), int16(s.PointerX), int16(s.PointerY), uint16(0)))
	case 43: // GetInputFocus
		c.reply(0, x11.Body(uint32(Root)))
	case 73: // GetImage
		x, y, w, h := i16(b, 4), i16(b, 6), u16(b, 8), u16(b, 10)
		if x < 0 || y < 0 || x+w > s.Width || y+h > s.Height {
			c.fail(8, major, 0, 0)
			return
		}
		c.reply(24, append(x11.Body(uint32(visual), make([]byte, 20)), s.image(x, y, w, h)...))
	case 98: // QueryExtension
		name := string(b[4 : 4+u16(b, 0)])
		ext := map[string][3]byte{
			x11.MITSHM: {shmMajor, 0, 0}, x11.Damage: {damageMajor, DamageEvent, 0},
			x11.XFixes: {fixesMajor, FixesEvent, 0}, x11.XTest: {xtestMajor, 0, 0},
			x11.RandR: {randrMajor, RandREvent, 0}, "BIG-REQUESTS": {bigMajor, 0, 0},
		}
		e, ok := ext[name]
		if name == x11.RandR && s.NoRandR {
			ok = false
		}
		c.reply(0, x11.Body(ok, e[0], e[1], e[2]))
	case 100: // ChangeKeyboardMapping
		first, per := int(b[0]), int(b[1])
		for i := range int(data) {
			var row [PerCode]uint32
			for j := range min(per, PerCode) {
				row[j] = u32(b, 4+4*(i*per+j))
			}
			s.Keymap[first+i-MinKeycode] = row
		}
		for _, cl := range s.clients {
			cl.event(x11.MappingNotify, 0, x11.Body(uint8(1), uint8(first), data))
		}
	case 101: // GetKeyboardMapping
		first, count := int(b[0]), int(b[1])
		var syms []uint32
		for code := first; code < first+count; code++ {
			syms = append(syms, s.Keymap[code-MinKeycode][:]...)
		}
		c.reply(PerCode, x11.Body(make([]byte, 24), syms))
	case shmMajor:
		c.shm(data, b)
	case damageMajor:
		c.damage(data, b)
	case fixesMajor:
		c.fixes(data, b)
	case xtestMajor:
		c.xtest(data, b)
	case randrMajor:
		c.randr(data, b)
	case bigMajor:
		c.reply(0, x11.Body(uint32(1<<22)))
	default:
		c.fail(1, major, data, 0)
	}
}

// win returns window id, made on first use as another client's window or
// the root.
func (s *Server) win(id uint32) *window {
	w, ok := s.windows[id]
	if !ok {
		w = &window{masks: map[*client]uint32{}, props: map[uint32]property{}}
		s.windows[id] = w
	}
	return w
}

func (s *Server) propertyNotify(id, prop uint32, state byte) {
	for cl, mask := range s.win(id).masks {
		if mask&x11.PropertyChangeMask != 0 {
			cl.event(x11.PropertyNotify, 0, x11.Body(id, prop, s.tick(), state))
		}
	}
}

func (s *Server) notifyOwner(sel, win uint32) {
	at := s.tick()
	for _, cl := range s.clients {
		if mask, ok := cl.selInput[sel]; ok && mask != 0 {
			cl.event(FixesEvent, 0, x11.Body(uint32(Root), win, sel, at, at))
		}
	}
}

// image returns the screen's pixels in area as BGRA bytes.
func (s *Server) image(x, y, w, h int) []byte {
	b := make([]byte, 0, w*h*4)
	for row := y; row < y+h; row++ {
		for col := x; col < x+w; col++ {
			b = binary.LittleEndian.AppendUint32(b, s.Pixel(col, row))
		}
	}
	return b
}

func (c *client) shm(minor byte, b []byte) {
	s := c.s
	switch minor {
	case 0:
		c.reply(1, x11.Body(uint16(1), uint16(2), uint16(0), uint16(0), uint8(2)))
	case 1: // Attach
		if s.NoSHM {
			c.fail(10, shmMajor, minor, 0)
			return
		}
		data, err := attach(int(u32(b, 4)))
		if err != nil {
			c.fail(10, shmMajor, minor, 0)
			return
		}
		s.segs[u32(b, 0)] = data
	case 2: // Detach
		if data, ok := s.segs[u32(b, 0)]; ok {
			detach(data)
			delete(s.segs, u32(b, 0))
		}
	case 4: // GetImage
		x, y, w, h := i16(b, 4), i16(b, 6), u16(b, 8), u16(b, 10)
		seg, ok := s.segs[u32(b, 20)]
		if !ok || x < 0 || y < 0 || x+w > s.Width || y+h > s.Height || w*h*4 > len(seg) {
			c.fail(8, shmMajor, minor, 0)
			return
		}
		copy(seg, s.image(x, y, w, h))
		c.reply(24, x11.Body(uint32(visual), uint32(w*h*4)))
	default:
		c.fail(1, shmMajor, minor, 0)
	}
}

func (c *client) damage(minor byte, b []byte) {
	s := c.s
	switch minor {
	case 0:
		c.reply(0, x11.Body(uint32(1), uint32(1)))
	case 1:
		s.damages[u32(b, 0)] = &damage{c: c}
	case 2:
		delete(s.damages, u32(b, 0))
	case 3:
		if d, ok := s.damages[u32(b, 0)]; ok {
			d.nonEmpty = false
		}
	default:
		c.fail(1, damageMajor, minor, 0)
	}
}

func (c *client) fixes(minor byte, b []byte) {
	s := c.s
	switch minor {
	case 0:
		c.reply(0, x11.Body(uint32(5), uint32(0)))
	case 2:
		c.selInput[u32(b, 4)] = u32(b, 8)
	case 3:
		c.cursorInput = u32(b, 4) != 0
	case 4:
		cur := s.cursor
		var px []byte
		for _, p := range cur.Pixels {
			px = binary.LittleEndian.AppendUint32(px, p)
		}
		c.reply(0, x11.Body(int16(s.PointerX), int16(s.PointerY), uint16(cur.Width), uint16(cur.Height),
			uint16(cur.HotX), uint16(cur.HotY), s.cursorSerial, uint32(0), uint32(0), px))
	default:
		c.fail(1, fixesMajor, minor, 0)
	}
}

func (c *client) xtest(minor byte, b []byte) {
	s := c.s
	switch minor {
	case 0:
		c.reply(2, x11.Body(uint16(2)))
	case 2:
		in := Input{Type: b[0], Detail: b[1], X: i16(b, 20), Y: i16(b, 22)}
		s.Inputs = append(s.Inputs, in)
		switch {
		case in.Type == x11.MotionNotify && in.Detail == 0:
			s.PointerX, s.PointerY = in.X, in.Y
		case in.Type == x11.MotionNotify:
			s.PointerX, s.PointerY = s.PointerX+in.X, s.PointerY+in.Y
		case in.Type == x11.KeyPress:
			s.typed = append(s.typed, s.Keymap[int(in.Detail)-MinKeycode][0])
		}
	case 3:
	default:
		c.fail(1, xtestMajor, minor, 0)
	}
}

// Segments returns how many shared memory segments clients attached.
func (s *Server) Segments() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.segs)
}

// Input returns the events XTEST faked.
func (s *Server) Input() []Input {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.Inputs)
}
