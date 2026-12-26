package wire

import (
	"encoding/binary"
	"slices"
)

// The sound messages, which a server sends only to a client whose hello
// lists CapAudio, numbered in the room 40 to 47 kept for sound.
const TypeAudio Type = 40

// CapAudio, from a server, says it sends the sound its system plays and,
// from a client, that it plays it, so Audio goes only when both list it.
const CapAudio Capabilities = 1 << 13

// The sound's format: Opus packets decoded at 48 kHz in two channels, which
// both ends assume rather than negotiate, as every Opus decoder gives it.
const (
	AudioSampleRate = 48000
	AudioChannels   = 2
)

// Audio is one Opus packet of the server's sound, whose first sample was
// captured at Time on the server's session clock, as AccessUnit's Time, so
// the client plays it in step with the picture.
type Audio struct {
	Time int64
	Data []byte
}

func (*Audio) Type() Type { return TypeAudio }

func (m *Audio) appendTo(b []byte) []byte {
	b = slices.Grow(b, 8+uvarintLen(uint64(len(m.Data)))+len(m.Data))
	return appendBytes(binary.BigEndian.AppendUint64(b, uint64(m.Time)), m.Data)
}

func (m *Audio) decode(d *decoder) { m.Time, m.Data = d.int64(), d.bytes() }
