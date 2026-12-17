package dbus

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Type is a message's type.
type Type byte

const (
	TypeMethodCall   Type = 1
	TypeMethodReturn Type = 2
	TypeError        Type = 3
	TypeSignal       Type = 4
)

// FlagNoReplyExpected marks a method call whose caller takes no reply.
const FlagNoReplyExpected = 1

// Header fields, by code.
const (
	fieldPath        = 1
	fieldInterface   = 2
	fieldMember      = 3
	fieldErrorName   = 4
	fieldReplySerial = 5
	fieldDestination = 6
	fieldSender      = 7
	fieldSignature   = 8
	fieldUnixFDs     = 9
)

// maxMessage is the largest message D-Bus allows, 128 MiB.
const maxMessage = 128 << 20

// Message is a D-Bus message. Body holds values as the decoder reads them,
// and FDs the descriptors a received message carried, which Body's UnixFD
// values name.
type Message struct {
	Type        Type
	Flags       byte
	Serial      uint32
	Path        ObjectPath
	Interface   string
	Member      string
	ErrorName   string
	ReplySerial uint32
	Destination string
	Sender      string
	Signature   string
	Body        []any
	FDs         []int
}

// Encode returns m in wire format and the descriptors to send with it.
func (m *Message) Encode() ([]byte, []int, error) {
	var body encoder
	if err := body.values(m.Signature, m.Body); err != nil {
		return nil, nil, err
	}
	fields := []any{}
	add := func(code byte, v Variant) { fields = append(fields, []any{code, v}) }
	if m.Path != "" {
		add(fieldPath, Variant{"o", m.Path})
	}
	if m.Interface != "" {
		add(fieldInterface, Variant{"s", m.Interface})
	}
	if m.Member != "" {
		add(fieldMember, Variant{"s", m.Member})
	}
	if m.ErrorName != "" {
		add(fieldErrorName, Variant{"s", m.ErrorName})
	}
	if m.ReplySerial != 0 {
		add(fieldReplySerial, Variant{"u", m.ReplySerial})
	}
	if m.Destination != "" {
		add(fieldDestination, Variant{"s", m.Destination})
	}
	if m.Sender != "" {
		add(fieldSender, Variant{"s", m.Sender})
	}
	if m.Signature != "" {
		add(fieldSignature, Variant{"g", Signature(m.Signature)})
	}
	if len(body.fds) > 0 {
		add(fieldUnixFDs, Variant{"u", uint32(len(body.fds))})
	}
	e := encoder{buf: []byte{'l', byte(m.Type), m.Flags, 1}}
	e.u32(uint32(len(body.buf)))
	e.u32(m.Serial)
	if err := e.value("a(yv)", fields); err != nil {
		return nil, nil, err
	}
	e.align(8)
	e.buf = append(e.buf, body.buf...)
	if len(e.buf) > maxMessage {
		return nil, nil, errors.New("dbus: message too large")
	}
	return e.buf, body.fds, nil
}

// MessageSize returns the size of the message whose first 16 bytes head
// begins, once it knows.
func MessageSize(head []byte) (int, error) {
	var order binary.ByteOrder
	switch head[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return 0, fmt.Errorf("dbus: bad byte order %q", head[0])
	}
	body := int(order.Uint32(head[4:]))
	fields := int(order.Uint32(head[12:]))
	if body > maxMessage || fields > maxMessage {
		return 0, errors.New("dbus: message too large")
	}
	return (16+fields+7)/8*8 + body, nil
}

// DecodeMessage reads a whole message, taking the descriptors it carries
// from fds, and returns how many it took.
func DecodeMessage(data []byte, fds []int) (*Message, int, error) {
	if len(data) < 16 {
		return nil, 0, errShort
	}
	d := &decoder{buf: data, order: binary.LittleEndian}
	if data[0] == 'B' {
		d.order = binary.BigEndian
	}
	m := &Message{Type: Type(data[1]), Flags: data[2]}
	if data[3] != 1 {
		return nil, 0, fmt.Errorf("dbus: protocol version %d", data[3])
	}
	d.pos = 8
	m.Serial, _ = d.u32()
	fv, err := d.value("a(yv)")
	if err != nil {
		return nil, 0, err
	}
	nfds := 0
	for _, f := range fv.([]any) {
		f := f.([]any)
		v := f[1].(Variant).Value
		switch f[0].(byte) {
		case fieldPath:
			m.Path, _ = v.(ObjectPath)
		case fieldInterface:
			m.Interface, _ = v.(string)
		case fieldMember:
			m.Member, _ = v.(string)
		case fieldErrorName:
			m.ErrorName, _ = v.(string)
		case fieldReplySerial:
			m.ReplySerial, _ = v.(uint32)
		case fieldDestination:
			m.Destination, _ = v.(string)
		case fieldSender:
			m.Sender, _ = v.(string)
		case fieldSignature:
			s, _ := v.(Signature)
			m.Signature = string(s)
		case fieldUnixFDs:
			n, _ := v.(uint32)
			nfds = int(n)
		}
	}
	if nfds > len(fds) {
		return nil, 0, fmt.Errorf("dbus: message carries %d descriptors, %d arrived", nfds, len(fds))
	}
	m.FDs = fds[:nfds:nfds]
	if err := d.align(8); err != nil {
		return nil, nfds, err
	}
	d.fds = m.FDs
	if m.Body, err = d.values(m.Signature); err != nil {
		return nil, nfds, err
	}
	return m, nfds, nil
}

// Error is an error reply.
type Error struct {
	Name    string
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Name
	}
	return e.Name + ": " + e.Message
}

// replyError returns the error an error reply m carries.
func replyError(m *Message) error {
	e := &Error{Name: m.ErrorName}
	if len(m.Body) > 0 {
		e.Message, _ = m.Body[0].(string)
	}
	return e
}
