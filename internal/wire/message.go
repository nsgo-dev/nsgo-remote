package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"sync"
)

// Type is a message's type. Its value is part of the protocol: never
// renumber one, only add.
type Type uint8

const (
	TypeHello Type = iota + 1
	TypeBye
	TypeHeartbeat
	TypeView
	TypeAccessUnit
	TypeKeyframeRequest
	TypeCursorShape
	TypeCursorPosition
	TypeKey
	TypeText
	TypePointer
	TypeWheel
	TypeSAS
	TypeAuthRequest
	TypeAuthResponse
	TypePointerDelta
)

// A Message is one of the protocol's messages. Decoding ignores bytes after
// the fields a version knows, so a later version may append fields.
type Message interface {
	Type() Type
	appendTo(b []byte) []byte
	decode(d *decoder)
}

// Bye ends a session and says why.
type Bye struct{ Reason string }

// Heartbeat carries the sender's clock, in nanoseconds since its end of the
// session started, and echoes the last Time it heard with how long it held
// it, so the other end measures the round trip without synchronized clocks.
// Echo is zero until the sender has heard one.
type Heartbeat struct{ Time, Echo, Held int64 }

// View is the client view's size in physical pixels and its scale.
type View struct {
	Width, Height uint32
	Scale         float32
}

// AccessUnit is an encoded picture of Width × Height pixels, captured at
// Time on the server's session clock, the clock of its heartbeats. A Key unit
// decodes without the ones before it.
type AccessUnit struct {
	Width, Height uint32
	Time          int64
	Key           bool
	Data          []byte
}

// KeyframeRequest asks the server for a keyframe.
type KeyframeRequest struct{}

// CursorShape is the cursor's picture in straight RGBA rows, and its hot
// spot.
type CursorShape struct {
	Width, Height, HotX, HotY uint32
	Pixels                    []byte
}

// CursorPosition is the cursor's hot spot in the picture's pixels.
type CursorPosition struct {
	X, Y    int32
	Visible bool
}

// Key presses or releases a key by its USB HID usage on the keyboard page.
type Key struct {
	Usage uint16
	Down  bool
}

// Text is typed text, apart from the keys that typed it.
type Text struct{ Text string }

// Buttons are the pointer's pressed buttons.
type Buttons uint8

const (
	ButtonLeft Buttons = 1 << iota
	ButtonRight
	ButtonMiddle
	ButtonBack
	ButtonForward
)

// Pointer is the pointer's position in the picture's pixels and its pressed
// buttons.
type Pointer struct {
	X, Y    int32
	Buttons Buttons
}

// PointerDelta moves the pointer by DX and DY, right and down, as a mouse
// does, without placing it, and leaves Buttons pressed. They are the
// client's mouse motion in its physical pixels, one for one, so a game's
// sensitivity is the same however the picture is scaled, and raw input sees
// the motion a game warping a hidden cursor back reads. A client sends it
// only to a server that announced CapPointerDelta.
type PointerDelta struct {
	DX, DY  int32
	Buttons Buttons
}

// Wheel scrolls by DX and DY, in 120ths of a wheel notch, so precise
// scrolling keeps its fractions: a positive DY up and a positive DX right.
type Wheel struct{ DX, DY int32 }

// SAS asks the server to send the Secure Attention Sequence (Ctrl+Alt+Del).
type SAS struct{}

// AuthRequest tells the client the locked desktop requires credentials (for
// example macOS Screen Sharing username and password or a VNC password), along
// with an optional error or prompt message.
type AuthRequest struct {
	NeedUsername bool
	Message      string
}

// AuthResponse supplies the credentials requested by AuthRequest. Leaving both
// fields empty cancels the authentication attempt.
type AuthResponse struct {
	Username string
	Password string
}

func (*Hello) Type() Type           { return TypeHello }
func (*Bye) Type() Type             { return TypeBye }
func (*Heartbeat) Type() Type       { return TypeHeartbeat }
func (*View) Type() Type            { return TypeView }
func (*AccessUnit) Type() Type      { return TypeAccessUnit }
func (*KeyframeRequest) Type() Type { return TypeKeyframeRequest }
func (*CursorShape) Type() Type     { return TypeCursorShape }
func (*CursorPosition) Type() Type  { return TypeCursorPosition }
func (*Key) Type() Type             { return TypeKey }
func (*Text) Type() Type            { return TypeText }
func (*Pointer) Type() Type         { return TypePointer }
func (*PointerDelta) Type() Type    { return TypePointerDelta }
func (*Wheel) Type() Type           { return TypeWheel }
func (*SAS) Type() Type             { return TypeSAS }
func (*AuthRequest) Type() Type     { return TypeAuthRequest }
func (*AuthResponse) Type() Type    { return TypeAuthResponse }

// errUnknownType reports a message type this version does not know, which a
// reader skips.
var errUnknownType = errors.New("wire: unknown message type")

// marshal returns m's payload.
func marshal(m Message) []byte { return m.appendTo(nil) }

// unmarshal decodes a payload of type t. Decoding through concrete message
// pointers keeps decoder on the stack instead of escaping through interface
// dispatch on every message.
func unmarshal(t Type, payload []byte) (Message, error) {
	d := decoder{b: payload}
	var m Message
	switch t {
	case TypeAccessUnit:
		v := new(AccessUnit)
		v.decode(&d)
		m = v
	case TypePointer:
		v := new(Pointer)
		v.decode(&d)
		m = v
	case TypePointerDelta:
		v := new(PointerDelta)
		v.decode(&d)
		m = v
	case TypeKey:
		v := new(Key)
		v.decode(&d)
		m = v
	case TypeCursorPosition:
		v := new(CursorPosition)
		v.decode(&d)
		m = v
	case TypeAudio:
		v := new(Audio)
		v.decode(&d)
		m = v
	case TypeHeartbeat:
		v := new(Heartbeat)
		v.decode(&d)
		m = v
	case TypeFileData:
		v := new(FileData)
		v.decode(&d)
		m = v
	case TypeWheel:
		v := new(Wheel)
		v.decode(&d)
		m = v
	case TypeText:
		v := new(Text)
		v.decode(&d)
		m = v
	case TypeCursorShape:
		v := new(CursorShape)
		v.decode(&d)
		m = v
	case TypeKeyframeRequest:
		v := new(KeyframeRequest)
		v.decode(&d)
		m = v
	case TypeView:
		v := new(View)
		v.decode(&d)
		m = v
	case TypeHello:
		v := new(Hello)
		v.decode(&d)
		m = v
	case TypeBye:
		v := new(Bye)
		v.decode(&d)
		m = v
	case TypeSAS:
		v := new(SAS)
		v.decode(&d)
		m = v
	case TypeAuthRequest:
		v := new(AuthRequest)
		v.decode(&d)
		m = v
	case TypeAuthResponse:
		v := new(AuthResponse)
		v.decode(&d)
		m = v
	case TypePreferSharp:
		v := new(PreferSharp)
		v.decode(&d)
		m = v
	case TypeSaveData:
		v := new(SaveData)
		v.decode(&d)
		m = v
	case TypeLimits:
		v := new(Limits)
		v.decode(&d)
		m = v
	case TypePrivacyScreen:
		v := new(PrivacyScreen)
		v.decode(&d)
		m = v
	case TypePrivacyScreenState:
		v := new(PrivacyScreenState)
		v.decode(&d)
		m = v
	case TypeClipboard:
		v := new(Clipboard)
		v.decode(&d)
		m = v
	case TypeFileStart:
		v := new(FileStart)
		v.decode(&d)
		m = v
	case TypeFileEntry:
		v := new(FileEntry)
		v.decode(&d)
		m = v
	case TypeFileEnd:
		v := new(FileEnd)
		v.decode(&d)
		m = v
	case TypeFileResult:
		v := new(FileResult)
		v.decode(&d)
		m = v
	case TypeDisplayList:
		v := new(DisplayList)
		v.decode(&d)
		m = v
	case TypeSelectDisplay:
		v := new(SelectDisplay)
		v.decode(&d)
		m = v
	default:
		return nil, errUnknownType
	}
	if d.short {
		return nil, fmt.Errorf("wire: a short message of type %d", t)
	}
	return m, nil
}

func (m *Bye) appendTo(b []byte) []byte { return appendString(b, m.Reason) }
func (m *Bye) decode(d *decoder)        { m.Reason = d.string() }

func (m *Heartbeat) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint64(b, uint64(m.Time))
	b = binary.BigEndian.AppendUint64(b, uint64(m.Echo))
	return binary.BigEndian.AppendUint64(b, uint64(m.Held))
}

func (m *Heartbeat) decode(d *decoder) {
	m.Time, m.Echo, m.Held = d.int64(), d.int64(), d.int64()
}

func (m *View) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, m.Width)
	b = binary.BigEndian.AppendUint32(b, m.Height)
	return binary.BigEndian.AppendUint32(b, math.Float32bits(m.Scale))
}

func (m *View) decode(d *decoder) {
	m.Width, m.Height, m.Scale = d.uint32(), d.uint32(), math.Float32frombits(d.uint32())
}

func (m *AccessUnit) appendTo(b []byte) []byte {
	b = slices.Grow(b, 17+uvarintLen(uint64(len(m.Data)))+len(m.Data))
	b = binary.BigEndian.AppendUint32(b, m.Width)
	b = binary.BigEndian.AppendUint32(b, m.Height)
	b = binary.BigEndian.AppendUint64(b, uint64(m.Time))
	b = appendBool(b, m.Key)
	return appendBytes(b, m.Data)
}

func (m *AccessUnit) decode(d *decoder) {
	m.Width, m.Height, m.Time, m.Key, m.Data = d.uint32(), d.uint32(), d.int64(), d.bool(), d.bytes()
}

// Size tiers for pooled AccessUnit payloads returned by Conn.Receive.
// Pools are populated lazily on ReleaseAccessUnit so callers that do not
// recycle never pay over-allocation costs.
const (
	auTier0 = 64 << 10
	auTier1 = 256 << 10
	auTier2 = 1 << 20
	auTier3 = 2 << 20
)

var (
	auTierCaps = [4]int{auTier0, auTier1, auTier2, auTier3}
	auPools    [4]sync.Pool
)

func auTierForSize(size int) int {
	switch {
	case size <= auTier0:
		return 0
	case size <= auTier1:
		return 1
	case size <= auTier2:
		return 2
	case size <= auTier3:
		return 3
	default:
		return -1
	}
}

func acquireAccessUnit(size int) *AccessUnit {
	if idx := auTierForSize(size); idx >= 0 {
		if v := auPools[idx].Get(); v != nil {
			au := v.(*AccessUnit)
			if cap(au.Data) >= size {
				au.Data = au.Data[:size]
				return au
			}
			au.Data = make([]byte, size, auTierCaps[idx])
			return au
		}
	}
	return &AccessUnit{Data: make([]byte, size)}
}

// ReleaseAccessUnit returns an AccessUnit returned by Conn.Receive to the
// internal pool once its Data slice is no longer referenced.
func ReleaseAccessUnit(au *AccessUnit) {
	if au == nil {
		return
	}
	c := cap(au.Data)
	if c == 0 || c > auTier3 {
		return
	}
	idx := auTierForSize(c)
	au.Width, au.Height, au.Time, au.Key = 0, 0, 0, false
	au.Data = au.Data[:0]
	auPools[idx].Put(au)
}

func (*KeyframeRequest) appendTo(b []byte) []byte { return b }
func (*KeyframeRequest) decode(*decoder)          {}

func (m *CursorShape) appendTo(b []byte) []byte {
	b = slices.Grow(b, 16+uvarintLen(uint64(len(m.Pixels)))+len(m.Pixels))
	for _, v := range [...]uint32{m.Width, m.Height, m.HotX, m.HotY} {
		b = binary.BigEndian.AppendUint32(b, v)
	}
	return appendBytes(b, m.Pixels)
}

func (m *CursorShape) decode(d *decoder) {
	m.Width, m.Height, m.HotX, m.HotY, m.Pixels = d.uint32(), d.uint32(), d.uint32(), d.uint32(), d.bytes()
}

func (m *CursorPosition) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(m.X))
	b = binary.BigEndian.AppendUint32(b, uint32(m.Y))
	return appendBool(b, m.Visible)
}

func (m *CursorPosition) decode(d *decoder) {
	m.X, m.Y, m.Visible = int32(d.uint32()), int32(d.uint32()), d.bool()
}

func (m *Key) appendTo(b []byte) []byte {
	return appendBool(binary.BigEndian.AppendUint16(b, m.Usage), m.Down)
}

func (m *Key) decode(d *decoder) { m.Usage, m.Down = d.uint16(), d.bool() }

func (m *Text) appendTo(b []byte) []byte { return appendString(b, m.Text) }
func (m *Text) decode(d *decoder)        { m.Text = d.string() }

func (m *Pointer) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(m.X))
	b = binary.BigEndian.AppendUint32(b, uint32(m.Y))
	return append(b, byte(m.Buttons))
}

func (m *Pointer) decode(d *decoder) {
	m.X, m.Y, m.Buttons = int32(d.uint32()), int32(d.uint32()), Buttons(d.byte())
}

func (m *PointerDelta) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(m.DX))
	b = binary.BigEndian.AppendUint32(b, uint32(m.DY))
	return append(b, byte(m.Buttons))
}

func (m *PointerDelta) decode(d *decoder) {
	m.DX, m.DY, m.Buttons = int32(d.uint32()), int32(d.uint32()), Buttons(d.byte())
}

func (m *Wheel) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(m.DX))
	return binary.BigEndian.AppendUint32(b, uint32(m.DY))
}

func (m *Wheel) decode(d *decoder) { m.DX, m.DY = int32(d.uint32()), int32(d.uint32()) }

func (*SAS) appendTo(b []byte) []byte { return b }
func (*SAS) decode(*decoder)          {}

func (m *AuthRequest) appendTo(b []byte) []byte {
	return appendString(appendBool(b, m.NeedUsername), m.Message)
}

func (m *AuthRequest) decode(d *decoder) {
	m.NeedUsername, m.Message = d.bool(), d.string()
}

func (m *AuthResponse) appendTo(b []byte) []byte {
	return appendString(appendString(b, m.Username), m.Password)
}

func (m *AuthResponse) decode(d *decoder) {
	m.Username, m.Password = d.string(), d.string()
}

func uvarintLen(v uint64) int {
	if v < 1<<7 {
		return 1
	}
	return (bits.Len64(v) + 6) / 7
}

func appendBool(b []byte, v bool) []byte {
	if v {
		return append(b, 1)
	}
	return append(b, 0)
}

func appendBytes(b, v []byte) []byte {
	return append(binary.AppendUvarint(b, uint64(len(v))), v...)
}

func appendString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

// decoder reads fields from a payload; reading past its end sets short and
// yields zeros.
type decoder struct {
	b     []byte
	short bool
}

func (d *decoder) take(n int) []byte {
	if d.short || n > len(d.b) {
		d.short = true
		return nil
	}
	v := d.b[:n:n]
	d.b = d.b[n:]
	return v
}

func (d *decoder) byte() byte {
	if v := d.take(1); v != nil {
		return v[0]
	}
	return 0
}

func (d *decoder) bool() bool { return d.byte() != 0 }

func (d *decoder) uint16() uint16 {
	if v := d.take(2); v != nil {
		return binary.BigEndian.Uint16(v)
	}
	return 0
}

func (d *decoder) uint32() uint32 {
	if v := d.take(4); v != nil {
		return binary.BigEndian.Uint32(v)
	}
	return 0
}

func (d *decoder) int64() int64 {
	if v := d.take(8); v != nil {
		return int64(binary.BigEndian.Uint64(v))
	}
	return 0
}

func (d *decoder) uvarint() uint64 {
	if d.short {
		return 0
	}
	v, k := binary.Uvarint(d.b)
	if k <= 0 {
		d.short = true
		return 0
	}
	d.b = d.b[k:]
	return v
}

func (d *decoder) bytes() []byte {
	n, k := binary.Uvarint(d.b)
	if k <= 0 || n > uint64(len(d.b)-k) {
		d.short = true
		return nil
	}
	d.b = d.b[k:]
	return d.take(int(n))
}

// optionalUvarint reads a field a later version appended, or 0 when the
// payload ends before it.
func (d *decoder) optionalUvarint() uint64 {
	if d.short || len(d.b) == 0 {
		return 0
	}
	n, k := binary.Uvarint(d.b)
	if k <= 0 {
		d.short = true
		return 0
	}
	d.b = d.b[k:]
	return n
}

func (d *decoder) string() string { return string(d.bytes()) }
