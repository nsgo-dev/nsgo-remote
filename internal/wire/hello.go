package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
)

// The protocol versions this build speaks.
const (
	MinVersion = 1
	MaxVersion = 1
)

// magic starts every Hello, so a stream that is not NSGo Remote fails at
// once instead of being read as frames.
const magic = "NSGR"

// Hello opens a session from each end: the versions it speaks, the codecs it
// supports in its order of preference, from the client its view, and the
// capabilities it has. Its magic and versions come first in every version,
// so any version can read them; what follows is the lowest version's.
type Hello struct {
	MinVersion, MaxVersion uint16
	Codecs                 []string
	View                   View
	// Capabilities follow the view, so an end that predates them reads none
	// and the other ignores them.
	Capabilities Capabilities
}

// Capabilities are optional features of one end, which the other uses only
// when announced, so ends of one version need not have the same.
type Capabilities uint64

const (
	// CapPointerDelta says the server injects PointerDelta.
	CapPointerDelta Capabilities = 1 << iota
)

// Clipboard and file features, numbered apart from input's.
const (
	// CapClipboard takes Clipboard messages and clipboard file transfers.
	CapClipboard Capabilities = 1 << 8
	// CapFiles takes file transfers a user sends: from a client, files
	// dropped on its view or picked in it.
	CapFiles Capabilities = 1 << 9
	// CapClipboardSendOnly, beside CapClipboard, says the end sends its
	// clipboard but takes none of the other's. A peer that predates it
	// sends anyway, and the end drops what comes.
	CapClipboardSendOnly Capabilities = 1 << 10
	// CapServerFiles, from a client, takes the files its server's user
	// sends, so a server sends them only to a client that announced it.
	CapServerFiles Capabilities = 1 << 11
)

// CapDisplays lists the server's displays and switches the one shown, by
// DisplayList and SelectDisplay. Without it on both ends, the session shows
// the server's primary display.
const CapDisplays Capabilities = 1 << 12

// CapReadOnly tells the peer that this end runs read-only: from a server, the
// session is server-enforced read-only; from a client, the client connects
// read-only. Bit 1<<13 is CapAudio in audio.go.
const CapReadOnly Capabilities = 1 << 14

// Has reports whether c holds every feature of f.
func (c Capabilities) Has(f Capabilities) bool { return c&f == f }

func (m *Hello) appendTo(b []byte) []byte {
	b = append(b, magic...)
	b = binary.BigEndian.AppendUint16(b, m.MinVersion)
	b = binary.BigEndian.AppendUint16(b, m.MaxVersion)
	b = binary.AppendUvarint(b, uint64(len(m.Codecs)))
	for _, c := range m.Codecs {
		b = appendString(b, c)
	}
	b = m.View.appendTo(b)
	return binary.AppendUvarint(b, uint64(m.Capabilities))
}

func (m *Hello) decode(d *decoder) {
	if string(d.take(len(magic))) != magic {
		d.short = true
		return
	}
	m.MinVersion, m.MaxVersion = d.uint16(), d.uint16()
	if m.MinVersion > MaxVersion || m.MaxVersion < MinVersion {
		return // a version this build cannot read the rest of
	}
	n, k := binary.Uvarint(d.b)
	if k <= 0 || n > uint64(len(d.b)) {
		d.short = true
		return
	}
	d.b = d.b[k:]
	m.Codecs = make([]string, 0, n)
	for range n {
		m.Codecs = append(m.Codecs, d.string())
	}
	m.View.decode(d)
	m.Capabilities = Capabilities(d.optionalUvarint())
}

// version returns the highest version both hellos speak.
func version(local, remote *Hello) (uint16, bool) {
	v := min(local.MaxVersion, remote.MaxVersion)
	return v, v >= max(local.MinVersion, remote.MinVersion)
}

// ChooseCodec returns the first of the server's codecs the client supports,
// so both ends choose the same without another message.
func ChooseCodec(server, client []string) (string, bool) {
	for _, c := range server {
		if slices.Contains(client, c) {
			return c, true
		}
	}
	return "", false
}

// VersionError reports that the two ends speak no common version.
type VersionError struct {
	Local, Remote [2]uint16
}

func (e *VersionError) Error() string {
	return fmt.Sprintf("wire: no common protocol version: this end speaks %d to %d, the other %d to %d",
		e.Local[0], e.Local[1], e.Remote[0], e.Remote[1])
}

// ClosedError reports that the other end ended the session, and why.
type ClosedError struct{ Reason string }

func (e *ClosedError) Error() string { return "wire: the other end ended the session: " + e.Reason }

var (
	// ErrClosed reports that this end closed the connection.
	ErrClosed = errors.New("wire: connection closed")
	// ErrTimeout reports that the other end missed a run of heartbeats.
	ErrTimeout = errors.New("wire: the other end missed its heartbeats")
	// ErrQueueFull reports that the stream stopped taking control and input
	// messages.
	ErrQueueFull = errors.New("wire: send queue full")
	// errNotHello reports a stream that does not start with a Hello.
	errNotHello = errors.New("wire: the stream did not start with a hello")
)
