//go:build linux

package x11

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// The extensions' names.
const (
	MITSHM = "MIT-SHM"
	Damage = "DAMAGE"
	XFixes = "XFIXES"
	XTest  = "XTEST"
	RandR  = "RANDR"
)

// Init returns the extension name once it agreed on a version with the
// server, which XFIXES and DAMAGE need before any other request.
func (c *Conn) Init(name string) (Extension, error) {
	ext, err := c.Need(name)
	if err != nil {
		return ext, err
	}
	c.mu.Lock()
	done := c.inited[name]
	c.mu.Unlock()
	if done {
		return ext, nil
	}
	var r []byte
	switch name {
	case MITSHM:
		r, err = c.Call(ext.Major, 0, nil)
	case Damage:
		r, err = c.Call(ext.Major, 0, Body(uint32(1), uint32(1)))
	case XFixes:
		r, err = c.Call(ext.Major, 0, Body(uint32(5), uint32(0)))
	case XTest:
		r, err = c.Call(ext.Major, 0, Body(uint8(2), uint8(0), uint16(2)))
	case RandR:
		if r, err = c.Call(ext.Major, 0, Body(uint32(1), uint32(5))); err == nil {
			major, minor := binary.LittleEndian.Uint32(r[8:]), binary.LittleEndian.Uint32(r[12:])
			if major < 1 || major == 1 && minor < 3 {
				err = fmt.Errorf("x11: the server's RANDR is %d.%d, not 1.3 or later", major, minor)
			}
		}
	}
	if err != nil {
		return ext, err
	}
	c.mu.Lock()
	c.inited[name] = true
	c.mu.Unlock()
	return ext, nil
}

// Area is a rectangle of the screen, in pixels.
type Area struct{ X, Y, Width, Height int }

// Geometry returns the size of window, as of the root its screen's.
func (c *Conn) Geometry(window uint32) (Area, error) {
	r, err := c.Call(opGetGeometry, 0, Body(window))
	if err != nil {
		return Area{}, err
	}
	return Area{
		X: int(int16(binary.LittleEndian.Uint16(r[12:]))), Y: int(int16(binary.LittleEndian.Uint16(r[14:]))),
		Width: int(binary.LittleEndian.Uint16(r[16:])), Height: int(binary.LittleEndian.Uint16(r[18:])),
	}, nil
}

// Pointer returns where the pointer is on the root window, and false
// while it is on another screen.
func (c *Conn) Pointer() (x, y int, onScreen bool, err error) {
	r, err := c.Call(opQueryPointer, 0, Body(c.Screen.Root))
	if err != nil {
		return 0, 0, false, err
	}
	return int(int16(binary.LittleEndian.Uint16(r[16:]))), int(int16(binary.LittleEndian.Uint16(r[18:]))), r[1] != 0, nil
}

// GetImage returns the pixels of area of drawable in ZPixmap format, rows
// of the depth's bits per pixel padded to 32 bits.
func (c *Conn) GetImage(drawable uint32, a Area) ([]byte, error) {
	r, err := c.Call(opGetImage, 2, Body(drawable, int16(a.X), int16(a.Y), uint16(a.Width), uint16(a.Height), uint32(0xFFFFFFFF)))
	if err != nil {
		return nil, err
	}
	return r[32:], nil
}

// Segment is a System V shared memory segment the server attached, which
// MIT-SHM copies images into.
type Segment struct {
	conn  *Conn
	major byte
	ID    uint32
	Data  []byte
}

// NewSegment returns a segment of size bytes, once the server attached it.
// It fails where the server cannot reach this process's memory, as over
// another IPC namespace.
func (c *Conn) NewSegment(size int) (*Segment, error) {
	ext, err := c.Init(MITSHM)
	if err != nil {
		return nil, err
	}
	shmid, data, err := sysvSegment(size)
	if err != nil {
		return nil, err
	}
	s := &Segment{conn: c, major: ext.Major, ID: c.NewID(), Data: data}
	err = c.Check(ext.Major, 1, Body(s.ID, uint32(shmid), false, uint8(0), uint16(0)))
	// The segment lives on while the server and this process attach it.
	sysvRemove(shmid)
	if err != nil {
		sysvDetach(data)
		return nil, fmt.Errorf("x11: the server cannot attach shared memory: %w", err)
	}
	return s, nil
}

// GetImage copies area of drawable into the segment in ZPixmap format.
func (s *Segment) GetImage(drawable uint32, a Area) error {
	_, err := s.conn.Call(s.major, 4, Body(drawable, int16(a.X), int16(a.Y), uint16(a.Width), uint16(a.Height),
		uint32(0xFFFFFFFF), uint8(2), uint8(0), uint16(0), s.ID, uint32(0)))
	return err
}

// Destroy detaches the segment from the server and this process.
func (s *Segment) Destroy() {
	s.conn.Send(s.major, 2, Body(s.ID))
	sysvDetach(s.Data)
	s.Data = nil
}

// DAMAGE's report level that sends one event as an empty damage changes.
const DamageReportNonEmpty = 3

// DamageNotify is DAMAGE's event, after its first.
const DamageNotify = 0

// NewDamage starts tracking what changes in drawable, reporting at level.
func (c *Conn) NewDamage(drawable uint32, level byte) (uint32, error) {
	ext, err := c.Init(Damage)
	if err != nil {
		return 0, err
	}
	id := c.NewID()
	return id, c.Check(ext.Major, 1, Body(id, drawable, level, uint8(0), uint16(0)))
}

// Repair empties damage, so the next change reports again.
func (c *Conn) Repair(damage uint32) error {
	ext, err := c.Init(Damage)
	if err != nil {
		return err
	}
	return c.Send(ext.Major, 3, Body(damage, uint32(0), uint32(0)))
}

// XFIXES's events after its first, and its masks.
const (
	XFixesSelectionNotify = 0
	XFixesCursorNotify    = 1

	CursorNotifyMask            = 1
	SetSelectionOwnerNotifyMask = 1
	SelectionWindowDestroyMask  = 2
	SelectionClientCloseMask    = 4
)

// SelectCursorInput asks for an event whenever the cursor's image changes.
func (c *Conn) SelectCursorInput(window, mask uint32) error {
	ext, err := c.Init(XFixes)
	if err != nil {
		return err
	}
	return c.Check(ext.Major, 3, Body(window, mask))
}

// SelectSelectionInput asks for an event whenever selection's owner changes.
func (c *Conn) SelectSelectionInput(window, selection, mask uint32) error {
	ext, err := c.Init(XFixes)
	if err != nil {
		return err
	}
	return c.Check(ext.Major, 2, Body(window, selection, mask))
}

// CursorImage is the cursor's image in premultiplied ARGB, 4 bytes a pixel
// in B, G, R, A order, and where the pointer is on the root window.
type CursorImage struct {
	X, Y, Width, Height, HotX, HotY int
	Serial                          uint32
	Pixels                          []byte
}

// Cursor returns the cursor's image.
func (c *Conn) Cursor() (CursorImage, error) {
	ext, err := c.Init(XFixes)
	if err != nil {
		return CursorImage{}, err
	}
	r, err := c.Call(ext.Major, 4, nil)
	if err != nil {
		return CursorImage{}, err
	}
	u16 := func(o int) int { return int(binary.LittleEndian.Uint16(r[o:])) }
	im := CursorImage{
		X: int(int16(u16(8))), Y: int(int16(u16(10))), Width: u16(12), Height: u16(14),
		HotX: u16(16), HotY: u16(18), Serial: binary.LittleEndian.Uint32(r[20:]),
	}
	if n := im.Width * im.Height * 4; 32+n <= len(r) {
		im.Pixels = r[32 : 32+n]
	} else {
		return CursorImage{}, errors.New("x11: the cursor's image is malformed")
	}
	return im, nil
}

// XTEST's fake events.
const (
	KeyPress      = 2
	KeyRelease    = 3
	ButtonPress   = 4
	ButtonRelease = 5
	MotionNotify  = 6
)

// FakeInput makes the server act as if an input device sent the event:
// detail is a key code, a button, or for motion 1 when relative; x and y
// are where motion goes on root, or by how much when relative.
func (c *Conn) FakeInput(typ, detail byte, x, y int) error {
	ext, err := c.Init(XTest)
	if err != nil {
		return err
	}
	return c.Send(ext.Major, 2, Body(typ, detail, uint16(0), uint32(0), c.Screen.Root,
		uint32(0), uint32(0), int16(x), int16(y), uint32(0), uint16(0), uint8(0), uint8(0)))
}

// Impervious lets the connection's requests through while another client
// grabs the server.
func (c *Conn) Impervious() error {
	ext, err := c.Init(XTest)
	if err != nil {
		return err
	}
	return c.Send(ext.Major, 3, Body(true, uint8(0), uint16(0)))
}

// KeyboardMapping returns the keysyms of count key codes from first,
// perCode for each.
func (c *Conn) KeyboardMapping(first, count int) (perCode int, syms []uint32, err error) {
	r, err := c.Call(opGetKeyboardMapping, 0, Body(uint8(first), uint8(count), uint16(0)))
	if err != nil {
		return 0, nil, err
	}
	perCode = int(r[1])
	n := int(binary.LittleEndian.Uint32(r[4:]))
	for i := range n {
		syms = append(syms, binary.LittleEndian.Uint32(r[32+4*i:]))
	}
	return perCode, syms, nil
}

// ChangeKeyboardMapping sets the keysyms of len(syms)/perCode key codes
// from first.
func (c *Conn) ChangeKeyboardMapping(first, perCode int, syms []uint32) error {
	return c.Send(opChangeKeyboardMapping, uint8(len(syms)/perCode), Body(uint8(first), uint8(perCode), uint16(0), syms))
}

// SelectInput sets the events of window the connection takes.
func (c *Conn) SelectInput(window, mask uint32) error {
	return c.Send(opChangeWindowAttributes, 0, Body(window, uint32(cwEventMask), mask))
}

// NewWindow makes an unmapped input-only window, as an owner of
// selections, taking the events of mask.
func (c *Conn) NewWindow(mask uint32) (uint32, error) {
	id := c.NewID()
	err := c.Check(opCreateWindow, 0, Body(id, c.Screen.Root, int16(-1), int16(-1), uint16(1), uint16(1),
		uint16(0), uint16(2), uint32(0), uint32(cwOverrideRedirect|cwEventMask), uint32(1), mask))
	return id, err
}

// DestroyWindow destroys window.
func (c *Conn) DestroyWindow(window uint32) error {
	return c.Send(opDestroyWindow, 0, Body(window))
}

// Property is a window property's type, format in bits and value, with the
// bytes left after it.
type Property struct {
	Type   uint32
	Format byte
	Value  []byte
	After  uint32
}

// GetProperty reads up to length bytes of property on window, deleting it
// once read whole when del.
func (c *Conn) GetProperty(window, property uint32, del bool, length int) (Property, error) {
	r, err := c.Call(opGetProperty, boolByte(del), Body(window, property, uint32(0), uint32(0), uint32((length+3)/4)))
	if err != nil {
		return Property{}, err
	}
	p := Property{Format: r[1], Type: binary.LittleEndian.Uint32(r[8:]), After: binary.LittleEndian.Uint32(r[12:])}
	n := int(binary.LittleEndian.Uint32(r[16:])) * int(max(p.Format, 8)) / 8
	if 32+n > len(r) {
		return Property{}, errors.New("x11: a property is malformed")
	}
	p.Value = r[32 : 32+n]
	return p, nil
}

// ChangeProperty sets property on window to data of typ in format bits,
// replacing it, or appending to it when appendTo.
func (c *Conn) ChangeProperty(window, property, typ uint32, format byte, data []byte, appendTo bool) error {
	mode := byte(0)
	if appendTo {
		mode = 2
	}
	return c.Send(opChangeProperty, mode, Body(window, property, typ, format, uint8(0), uint16(0),
		uint32(len(data)*8/int(format)), data))
}

// DeleteProperty deletes property from window.
func (c *Conn) DeleteProperty(window, property uint32) error {
	return c.Send(opDeleteProperty, 0, Body(window, property))
}

// SetSelectionOwner makes owner own selection as of time.
func (c *Conn) SetSelectionOwner(owner, selection, time uint32) error {
	return c.Send(opSetSelectionOwner, 0, Body(owner, selection, time))
}

// SelectionOwner returns the window owning selection, or 0.
func (c *Conn) SelectionOwner(selection uint32) (uint32, error) {
	r, err := c.Call(opGetSelectionOwner, 0, Body(selection))
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(r[8:]), nil
}

// ConvertSelection asks selection's owner to put it as target into
// property of requestor.
func (c *Conn) ConvertSelection(requestor, selection, target, property, time uint32) error {
	return c.Send(opConvertSelection, 0, Body(requestor, selection, target, property, time))
}

// NotifySelection tells requestor its selection request is done, in
// property, or refused when property is 0.
func (c *Conn) NotifySelection(requestor, selection, target, property, time uint32) error {
	ev := Body(uint8(SelectionNotify), uint8(0), uint16(0), time, requestor, selection, target, property)
	ev = append(ev, make([]byte, 32-len(ev))...)
	return c.Send(opSendEvent, 0, Body(requestor, uint32(0), ev))
}

// GrabServer holds every other client's requests until UngrabServer.
func (c *Conn) GrabServer() error { return c.Send(opGrabServer, 0, nil) }

// UngrabServer lets other clients' requests through again.
func (c *Conn) UngrabServer() error { return c.Send(opUngrabServer, 0, nil) }

func boolByte(b bool) byte {
	if b {
		return 1
	}
	return 0
}
