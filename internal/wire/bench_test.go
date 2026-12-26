package wire

import (
	"bytes"
	"io"
	"testing"
	"time"
)

func TestSendQueueReuseAndWrap(t *testing.T) {
	q := newSendQueue()
	// Repeatedly drain and refill control, audio, and bulk queues.
	for round := range 50 {
		for i := range 20 {
			if err := q.push(&Key{Usage: uint16(round*20 + i), Down: true}); err != nil {
				t.Fatalf("round %d push %d: %v", round, i, err)
			}
		}
		for i := range maxAudio + 5 {
			q.pushAudio(&Audio{Time: int64(round*100 + i)})
		}
		for i := range maxBulk {
			if w := q.pushBulk(&FileData{ID: uint32(round*10 + i)}); w != nil {
				t.Fatalf("round %d bulk %d blocked", round, i)
			}
		}
		for i := range 20 {
			m := q.pop(true, true)
			if k, ok := m.(*Key); !ok || k.Usage != uint16(round*20+i) {
				t.Fatalf("round %d key %d: got %#v", round, i, m)
			}
		}
		for i := range maxAudio {
			m := q.pop(true, true)
			want := int64(round*100 + 5 + i)
			if a, ok := m.(*Audio); !ok || a.Time != want {
				t.Fatalf("round %d audio %d: got %#v want %d", round, i, m, want)
			}
		}
		for i := range maxBulk {
			m := q.pop(true, true)
			if f, ok := m.(*FileData); !ok || f.ID != uint32(round*10+i) {
				t.Fatalf("round %d bulk %d: got %#v", round, i, m)
			}
		}
		if m := q.pop(true, true); m != nil {
			t.Fatalf("round %d expected empty, got %#v", round, m)
		}
	}
}

func BenchmarkAppendFrames_AccessUnit200KB(b *testing.B) {
	au := &AccessUnit{
		Width:  1920,
		Height: 1080,
		Time:   123456789,
		Key:    false,
		Data:   bytes.Repeat([]byte{0xab, 0xcd, 0xef, 0x01}, 50<<10), // 200 KiB
	}
	b.SetBytes(int64(len(au.Data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out := appendFrames(nil, TypeAccessUnit, marshal(au))
		if len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkFrameReader_AccessUnit200KB(b *testing.B) {
	au := &AccessUnit{
		Width:  1920,
		Height: 1080,
		Time:   123456789,
		Key:    false,
		Data:   bytes.Repeat([]byte{0xab, 0xcd, 0xef, 0x01}, 50<<10),
	}
	framed := appendFrames(nil, TypeAccessUnit, marshal(au))
	var sr bytes.Reader
	r := newFrameReader(&sr)
	b.SetBytes(int64(len(au.Data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		sr.Reset(framed)
		r.r.Reset(&sr)
		typ, payload, err := r.next()
		if err != nil {
			b.Fatal(err)
		}
		m, err := unmarshal(typ, payload)
		if err != nil || len(m.(*AccessUnit).Data) != len(au.Data) {
			b.Fatal("bad unmarshal")
		}
	}
}

func BenchmarkFrameReader_SmallMessages(b *testing.B) {
	msgs := []Message{
		&Pointer{X: 960, Y: 540, Buttons: ButtonLeft},
		&PointerDelta{DX: 12, DY: -4, Buttons: ButtonLeft},
		&Key{Usage: 0x04, Down: true},
		&CursorPosition{X: 960, Y: 540, Visible: true},
		&Heartbeat{Time: 1000, Echo: 900, Held: 5},
		&Audio{Time: 2000, Data: make([]byte, 160)},
	}
	var stream []byte
	for range 16 {
		for _, m := range msgs {
			stream = appendFrames(stream, m.Type(), marshal(m))
		}
	}
	totalMsgs := 16 * len(msgs)
	var sr bytes.Reader
	r := newFrameReader(&sr)
	b.SetBytes(int64(len(stream)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		sr.Reset(stream)
		r.r.Reset(&sr)
		for range totalMsgs {
			typ, payload, err := r.next()
			if err != nil {
				b.Fatal(err)
			}
			if _, err := unmarshal(typ, payload); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkSendQueue_PushPop(b *testing.B) {
	q := newSendQueue()
	ptr := &Pointer{X: 100, Y: 200}
	key := &Key{Usage: 0x04, Down: true}
	aud := &Audio{Time: 100, Data: make([]byte, 160)}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_ = q.push(ptr)
		_ = q.push(key)
		q.pushAudio(aud)
		_ = q.pop(true, true)
		_ = q.pop(true, true)
		_ = q.pop(true, true)
	}
}

// pipePair is a buffered in-memory io.ReadWriteCloser pair for Conn benchmarks.
type pipePair struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p pipePair) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p pipePair) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p pipePair) Close() error {
	_ = p.w.Close()
	return p.r.Close()
}

func newBenchConns(b *testing.B) (*Conn, *Conn) {
	b.Helper()
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	a := pipePair{r: r1, w: w2}
	c := pipePair{r: r2, w: w1}
	hb := Heartbeats{Interval: time.Hour, Timeout: time.Hour}
	done := make(chan *Conn, 1)
	go func() {
		conn, _, err := Open(c, Hello{Codecs: []string{"h264"}}, hb)
		if err != nil {
			panic(err)
		}
		done <- conn
	}()
	c1, _, err := Open(a, Hello{Codecs: []string{"h264"}}, hb)
	if err != nil {
		b.Fatal(err)
	}
	c2 := <-done
	b.Cleanup(func() {
		c1.Close("bench")
		c2.Close("bench")
	})
	return c1, c2
}

func BenchmarkConn_WriteRead_AccessUnit128KB(b *testing.B) {
	c1, c2 := newBenchConns(b)
	data := bytes.Repeat([]byte{0x12, 0x34, 0x56, 0x78}, 32<<10) // 128 KiB
	au := &AccessUnit{Width: 1920, Height: 1080, Time: 1, Key: true, Data: data}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		c1.SendPicture(au)
		m, err := c2.Receive()
		if err != nil {
			b.Fatal(err)
		}
		if len(m.(*AccessUnit).Data) != len(data) {
			b.Fatal("short data")
		}
	}
}

func BenchmarkConn_WriteRead_ControlAndAudio(b *testing.B) {
	c1, c2 := newBenchConns(b)
	ptr := &Pointer{X: 500, Y: 400, Buttons: ButtonLeft}
	key := &Key{Usage: 0x04, Down: true}
	aud := &Audio{Time: 100, Data: make([]byte, 160)}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := c1.Send(ptr); err != nil {
			b.Fatal(err)
		}
		if err := c1.Send(key); err != nil {
			b.Fatal(err)
		}
		c1.SendAudio(aud)
		for range 3 {
			if _, err := c2.Receive(); err != nil {
				b.Fatal(err)
			}
		}
	}
}
