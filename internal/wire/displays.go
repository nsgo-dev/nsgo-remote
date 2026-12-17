package wire

import (
	"encoding/binary"
	"math"
)

// The display messages, which a server sends and takes only when both
// hellos list CapDisplays. They are numbered apart from the others, after
// the room kept for sound, so features added alongside never take their
// values.
const (
	TypeDisplayList Type = 48 + iota
	TypeSelectDisplay
)

// AllDisplays is the ID that selects every display at once, laid out as the
// server's system arranges them.
const AllDisplays = "*"

// DisplayInfo is one of the server's displays: Width × Height is its mode
// in physical pixels, and X, Y its place in the picture of all displays.
type DisplayInfo struct {
	ID, Name      string
	X, Y          int32
	Width, Height uint32
	Scale         float32
	Primary       bool
}

// DisplayList is the server's displays and the one the picture shows, by
// ID or AllDisplays. The server sends it as a session starts, when the
// displays change and in answer to every SelectDisplay.
type DisplayList struct {
	Displays []DisplayInfo
	Shown    string
}

// SelectDisplay asks the server to show display ID, or every display with
// AllDisplays.
type SelectDisplay struct{ ID string }

func (*DisplayList) Type() Type   { return TypeDisplayList }
func (*SelectDisplay) Type() Type { return TypeSelectDisplay }

func newDisplayMessage(t Type) Message {
	switch t {
	case TypeDisplayList:
		return new(DisplayList)
	case TypeSelectDisplay:
		return new(SelectDisplay)
	}
	return nil
}

func (m *DisplayList) appendTo(b []byte) []byte {
	b = binary.AppendUvarint(b, uint64(len(m.Displays)))
	for _, d := range m.Displays {
		b = appendString(b, d.ID)
		b = appendString(b, d.Name)
		b = binary.BigEndian.AppendUint32(b, uint32(d.X))
		b = binary.BigEndian.AppendUint32(b, uint32(d.Y))
		b = binary.BigEndian.AppendUint32(b, d.Width)
		b = binary.BigEndian.AppendUint32(b, d.Height)
		b = binary.BigEndian.AppendUint32(b, math.Float32bits(d.Scale))
		b = appendBool(b, d.Primary)
	}
	return appendString(b, m.Shown)
}

func (m *DisplayList) decode(d *decoder) {
	n := d.uvarint()
	// Each display takes at least 19 bytes, which bounds what a short or
	// hostile count allocates.
	if n > uint64(len(d.b))/19 {
		d.short = true
		return
	}
	m.Displays = make([]DisplayInfo, 0, n)
	for range n {
		var v DisplayInfo
		v.ID, v.Name = d.string(), d.string()
		v.X, v.Y = int32(d.uint32()), int32(d.uint32())
		v.Width, v.Height = d.uint32(), d.uint32()
		v.Scale = math.Float32frombits(d.uint32())
		v.Primary = d.bool()
		m.Displays = append(m.Displays, v)
	}
	m.Shown = d.string()
}

func (m *SelectDisplay) appendTo(b []byte) []byte { return appendString(b, m.ID) }
func (m *SelectDisplay) decode(d *decoder)        { m.ID = d.string() }
