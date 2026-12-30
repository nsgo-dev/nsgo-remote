package wire

import (
	"encoding/binary"
	"slices"
	"sync"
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

// maxPooledAudio bounds the payload capacity retained in audioPool. Opus 10 ms
// packets are typically 80–300 bytes, well below 4 KiB.
const maxPooledAudio = 4096

var audioPool sync.Pool

func acquireAudio(size int) *Audio {
	if v := audioPool.Get(); v != nil {
		a := v.(*Audio)
		if cap(a.Data) >= size {
			a.Data = a.Data[:size]
			return a
		}
		a.Data = make([]byte, size, max(size, 512))
		return a
	}
	return &Audio{Data: make([]byte, size)}
}

// ReleaseAudio returns an Audio packet returned by Conn.Receive to the
// internal pool once its Data slice is no longer referenced.
func ReleaseAudio(a *Audio) {
	if a == nil || cap(a.Data) == 0 || cap(a.Data) > maxPooledAudio {
		return
	}
	a.Time = 0
	a.Data = a.Data[:0]
	audioPool.Put(a)
}
