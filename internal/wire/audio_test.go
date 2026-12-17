package wire

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

func TestAudioCompatible(t *testing.T) {
	if TypeAudio != 40 || CapAudio != 1<<13 {
		t.Fatalf("TypeAudio=%d CapAudio=%#x, want 40 and 1<<13", TypeAudio, CapAudio)
	}
	for _, c := range []Capabilities{CapPointerDelta, CapClipboard, CapFiles, CapClipboardSendOnly, CapServerFiles, CapDisplays} {
		if c&CapAudio != 0 {
			t.Errorf("CapAudio shares a bit with %#x", c)
		}
	}
	// A build from before sound reads a hello listing it and skips the
	// packets, going on with what follows.
	m, err := unmarshal(TypeHello, marshal(&Hello{MinVersion: 1, MaxVersion: 1, Codecs: []string{"h264"}, Capabilities: CapAudio | CapDisplays}))
	if err != nil || !m.(*Hello).Capabilities.Has(CapAudio|CapDisplays) {
		t.Fatalf("hello with CapAudio: %+v, %v", m, err)
	}
	old := newFrameReader(bytes.NewReader(appendFrames(appendFrames(nil, TypeAudio, marshal(&Audio{Time: 5, Data: []byte{1}})), TypeText, marshal(&Text{Text: "after"}))))
	for {
		typ, payload, err := old.next()
		if err != nil {
			t.Fatal(err)
		}
		if typ == TypeAudio {
			continue // a build without sound knows no such message and skips it
		}
		if m, _ := unmarshal(typ, payload); m.(*Text).Text != "after" {
			t.Errorf("after the skipped packet: %+v", m)
		}
		break
	}
}

// TestSendQueueAudio checks sound goes after control and ahead of pictures
// and bulk data, and that a full lane loses its oldest packets.
func TestSendQueueAudio(t *testing.T) {
	q := newSendQueue()
	q.pushPicture(&AccessUnit{Key: true}, 0)
	if wait := q.pushBulk(&FileData{ID: 1}); wait != nil {
		t.Fatal("the bulk lane is full")
	}
	q.pushAudio(&Audio{Time: 1})
	q.push(&Key{Usage: 4})
	want := []Type{TypeKey, TypeAudio, TypeAccessUnit, TypeFileData}
	for _, w := range want {
		if m := q.pop(true, true); m == nil || m.Type() != w {
			t.Fatalf("popped %v, want type %d", m, w)
		}
	}
	dropped := 0
	for i := range maxAudio + 5 {
		dropped += q.pushAudio(&Audio{Time: int64(i)})
	}
	if dropped != 5 {
		t.Errorf("dropped %d of %d packets, want 5", dropped, maxAudio+5)
	}
	for i := 5; i < maxAudio+5; i++ {
		m := q.pop(false, false)
		if a, ok := m.(*Audio); !ok || a.Time != int64(i) {
			t.Fatalf("popped %+v, want the packet of time %d", m, i)
		}
	}
	if m := q.pop(true, true); m != nil {
		t.Errorf("popped %+v from an empty queue", m)
	}
}

// TestAudioBetweenChunks checks a sound packet waits for at most the chunk
// of a large picture being written, and a stalled stream keeps only the
// lane's newest packets, counted as dropped.
func TestAudioBetweenChunks(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	defer b.Close()
	r := io.Reader(b)

	c.SendPicture(&AccessUnit{Key: true, Data: make([]byte, 8*chunkSize)})
	first := readHeader(t, r)
	if first[0] != byte(TypeAccessUnit)|moreFlag {
		t.Fatalf("first frame %x, want a chunk of the picture", first[0])
	}
	// The writer is blocked on the first chunk: these wait in the lane.
	for i := range maxAudio * 2 {
		c.SendAudio(&Audio{Time: int64(i), Data: []byte{byte(i)}})
	}
	if st := c.Stats(); st.AudioDropped != maxAudio {
		t.Errorf("AudioDropped = %d, want %d", st.AudioDropped, maxAudio)
	}
	skip(t, r, first)
	fr := newFrameReader(r)
	next := int64(maxAudio)
	deadline := time.Now().Add(5 * time.Second)
	for next < 2*maxAudio && time.Now().Before(deadline) {
		typ, payload, err := fr.next()
		if err != nil {
			t.Fatal(err)
		}
		switch typ {
		case TypeAudio:
			m, _ := unmarshal(typ, payload)
			if got := m.(*Audio).Time; got != next {
				t.Fatalf("packet of time %d, want %d", got, next)
			}
			next++
		case TypeAccessUnit:
			t.Fatal("the rest of the picture went before the sound")
		}
	}
}
