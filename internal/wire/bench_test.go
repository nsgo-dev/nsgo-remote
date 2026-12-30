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

func BenchmarkConn_WriteRead_AccessUnit128KB_Pooled(b *testing.B) {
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
		got := m.(*AccessUnit)
		if len(got.Data) != len(data) {
			b.Fatal("short data")
		}
		ReleaseAccessUnit(got)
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

func BenchmarkConn_WriteRead_ControlAndAudio_Pooled(b *testing.B) {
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
			m, err := c2.Receive()
			if err != nil {
				b.Fatal(err)
			}
			if a, ok := m.(*Audio); ok {
				ReleaseAudio(a)
			}
		}
	}
}

func BenchmarkFrameReader_AccessUnit128KB_Interleaved(b *testing.B) {
	au := &AccessUnit{
		Width:  1920,
		Height: 1080,
		Time:   123456789,
		Key:    false,
		Data:   bytes.Repeat([]byte{0xab, 0xcd, 0xef, 0x01}, 32<<10),
	}
	auPayload := marshal(au)
	ptrPayload := marshal(&Pointer{X: 960, Y: 540, Buttons: ButtonLeft})
	hbPayload := marshal(&Heartbeat{Time: 1000, Echo: 900, Held: 5})

	// Interleave Pointer and Heartbeat frames between AccessUnit chunks.
	var stream []byte
	rem := auPayload
	i := 0
	for len(rem) > chunkSize {
		stream = appendFrame(stream, byte(TypeAccessUnit)|moreFlag, rem[:chunkSize])
		rem = rem[chunkSize:]
		if i&1 == 0 {
			stream = appendFrame(stream, byte(TypePointer), ptrPayload)
		} else {
			stream = appendFrame(stream, byte(TypeHeartbeat), hbPayload)
		}
		i++
	}
	stream = appendFrame(stream, byte(TypeAccessUnit), rem)
	totalMsgs := 1 + i

	var sr bytes.Reader
	r := newFrameReader(&sr)
	b.SetBytes(int64(len(au.Data)))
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

func BenchmarkConn_WriteRead_FileData16KB(b *testing.B) {
	c1, c2 := newBenchConns(b)
	data := bytes.Repeat([]byte{0x55, 0xaa, 0x11, 0x22}, MaxFileData/4)
	fd := &FileData{ID: 1, Data: data}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := c1.SendBulk(b.Context(), fd); err != nil {
			b.Fatal(err)
		}
		m, err := c2.Receive()
		if err != nil {
			b.Fatal(err)
		}
		if len(m.(*FileData).Data) != len(data) {
			b.Fatal("short file data")
		}
	}
}

func BenchmarkConn_WriteRead_FileData16KB_Pooled(b *testing.B) {
	c1, c2 := newBenchConns(b)
	data := bytes.Repeat([]byte{0x55, 0xaa, 0x11, 0x22}, MaxFileData/4)
	fd := &FileData{ID: 1, Data: data}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := c1.SendBulk(b.Context(), fd); err != nil {
			b.Fatal(err)
		}
		m, err := c2.Receive()
		if err != nil {
			b.Fatal(err)
		}
		got := m.(*FileData)
		if len(got.Data) != len(data) {
			b.Fatal("short file data")
		}
		ReleaseFileData(got)
	}
}

func TestFrameReaderPartialOverflowAndTruncatedPeek(t *testing.T) {
	// Simultaneously interleave 6 chunked message types (> inline 4 slots) to
	// exercise partialOverflow as well as inline partial slots.
	msgs := []Message{
		&AccessUnit{Width: 100, Height: 50, Time: 1, Key: true, Data: bytes.Repeat([]byte{0x11}, chunkSize+17)},
		&CursorShape{Width: 64, Height: 64, HotX: 1, HotY: 2, Pixels: bytes.Repeat([]byte{0x22}, 2*chunkSize+13)},
		&FileData{ID: 7, Data: bytes.Repeat([]byte{0x33}, 2*chunkSize+19)},
		&Clipboard{Text: "hi", PNG: bytes.Repeat([]byte{0x44}, 2*chunkSize+23), Skipped: 5},
		&Text{Text: string(bytes.Repeat([]byte("a"), 3*chunkSize+29))},
		&Bye{Reason: string(bytes.Repeat([]byte("b"), 3*chunkSize+31))},
	}
	type chunked struct {
		t    Type
		rem  []byte
		want Message
	}
	items := make([]chunked, len(msgs))
	for i, m := range msgs {
		items[i] = chunked{t: m.Type(), rem: marshal(m), want: m}
	}
	var stream []byte
	for {
		any := false
		for i := range items {
			if len(items[i].rem) == 0 {
				continue
			}
			any = true
			if len(items[i].rem) > chunkSize {
				stream = appendFrame(stream, byte(items[i].t)|moreFlag, items[i].rem[:chunkSize])
				items[i].rem = items[i].rem[chunkSize:]
			} else {
				stream = appendFrame(stream, byte(items[i].t), items[i].rem)
				items[i].rem = nil
			}
		}
		if !any {
			break
		}
	}
	r := newFrameReader(bytes.NewReader(stream))
	got := map[Type]Message{}
	for range msgs {
		typ, payload, err := r.next()
		if err != nil {
			t.Fatal(err)
		}
		m, err := unmarshal(typ, payload)
		if err != nil {
			t.Fatal(err)
		}
		got[typ] = m
	}
	for _, want := range msgs {
		g := got[want.Type()]
		if g == nil || !bytes.Equal(marshal(g), marshal(want)) {
			t.Fatalf("type %d mismatch", want.Type())
		}
	}

	if r.partialN != 0 || len(r.partialOverflow) != 0 {
		t.Fatalf("leaked partial entries: partialN=%d overflow=%d", r.partialN, len(r.partialOverflow))
	}

	// Truncated first chunk of multi-chunk AccessUnit must return ErrUnexpectedEOF.
	trunc := appendFrame(nil, byte(TypeAccessUnit)|moreFlag, make([]byte, 100))
	trunc = trunc[:headerSize+10]
	if _, _, err := newFrameReader(bytes.NewReader(trunc)).next(); err != io.ErrUnexpectedEOF {
		t.Fatalf("truncated multi-chunk AccessUnit: got %v, want ErrUnexpectedEOF", err)
	}

	// Verify chunkHint computes exact size for multi-chunk Clipboard PNGs and
	// zero-length frames (SAS, KeyframeRequest) decode cleanly.
	clip := &Clipboard{Text: "clip", PNG: bytes.Repeat([]byte{0x89}, 3*chunkSize+77)}
	clipPayload := marshal(clip)
	if hint := chunkHint(TypeClipboard, clipPayload[:64], chunkSize); hint != len(clipPayload) {
		t.Fatalf("chunkHint(TypeClipboard) = %d, want %d", hint, len(clipPayload))
	}
	var zeroStream []byte
	zeroStream = appendFrames(zeroStream, TypeSAS, nil)
	zeroStream = appendFrames(zeroStream, TypeKeyframeRequest, nil)
	zr := newFrameReader(bytes.NewReader(zeroStream))
	for _, wantType := range []Type{TypeSAS, TypeKeyframeRequest} {
		typ, payload, err := zr.next()
		if err != nil || typ != wantType || len(payload) != 0 {
			t.Fatalf("zero frame: typ=%d len=%d err=%v, want typ=%d", typ, len(payload), err, wantType)
		}
	}
}

func TestPooledFileDataAndOnWritten(t *testing.T) {
	a, b := newTestConnPair(t)

	// Verify OnWritten fires and ReleaseFileData recycles cleanly across normal,
	// empty, and full MaxFileData chunks.
	cases := [][]byte{
		{},
		[]byte("hello world"),
		bytes.Repeat([]byte{0x3c, 0xa5, 0x5a, 0xc3}, MaxFileData/4),
	}
	for i, want := range cases {
		done := make(chan struct{}, 1)
		fd := &FileData{
			ID:        uint32(i + 1),
			Data:      want,
			OnWritten: func() { done <- struct{}{} },
		}
		if err := a.SendBulk(t.Context(), fd); err != nil {
			t.Fatalf("case %d SendBulk: %v", i, err)
		}
		m, err := b.Receive()
		if err != nil {
			t.Fatalf("case %d Receive: %v", i, err)
		}
		<-done
		got, ok := m.(*FileData)
		if !ok || got.ID != uint32(i+1) || !bytes.Equal(got.Data, want) {
			t.Fatalf("case %d mismatch: got %+v", i, got)
		}
		ReleaseFileData(got)
	}

	// Verify forward-compat trailing bytes and short FileData errors in
	// readPooledFileData.
	payload := append(marshal(&FileData{ID: 9, Data: []byte("abc")}), 0xde, 0xad)
	stream := appendFrame(nil, byte(TypeFileData), payload)
	fr := newFrameReader(bytes.NewReader(stream))
	_, _, msg, err := fr.nextMessage()
	if err != nil {
		t.Fatalf("trailing FileData: %v", err)
	}
	got := msg.(*FileData)
	if got.ID != 9 || string(got.Data) != "abc" {
		t.Fatalf("trailing FileData got %+v", got)
	}
	ReleaseFileData(got)

	// Short/truncated length inside FileData payload must fail.
	bad := appendFrame(nil, byte(TypeFileData), []byte{0, 0, 0, 1, 50, 'a', 'b'})
	if _, _, _, err := newFrameReader(bytes.NewReader(bad)).nextMessage(); err == nil {
		t.Fatal("expected error for short FileData payload")
	}
}

func TestPooledAccessUnitAndAudio(t *testing.T) {
	a, b := newTestConnPair(t)

	// Single-chunk and multi-chunk AccessUnits across size tiers, plus Audio.
	for i, size := range []int{0, 128, chunkSize - 32, chunkSize + 19, 128 << 10, 300 << 10} {
		data := bytes.Repeat([]byte{byte(i + 1), 0x5a, 0xa5, 0x3c}, size/4+1)[:size]
		want := &AccessUnit{Width: 1920, Height: 1080, Time: int64(i * 1000), Key: i&1 == 0, Data: data}
		a.SendPicture(want)
		m, err := b.Receive()
		if err != nil {
			t.Fatalf("size=%d Receive: %v", size, err)
		}
		got, ok := m.(*AccessUnit)
		if !ok || got.Width != want.Width || got.Height != want.Height || got.Time != want.Time || got.Key != want.Key || !bytes.Equal(got.Data, want.Data) {
			t.Fatalf("size=%d mismatch", size)
		}
		ReleaseAccessUnit(got)
	}

	// Audio packets (empty, normal Opus, >4KiB fallback).
	for i, size := range []int{0, 160, 1024, 5000} {
		data := bytes.Repeat([]byte{byte(i + 7), 0xee}, size/2+1)[:size]
		a.SendAudio(&Audio{Time: int64(i * 10_000_000), Data: data})
		m, err := b.Receive()
		if err != nil {
			t.Fatalf("audio size=%d Receive: %v", size, err)
		}
		got, ok := m.(*Audio)
		if !ok || got.Time != int64(i*10_000_000) || !bytes.Equal(got.Data, data) {
			t.Fatalf("audio size=%d mismatch", size)
		}
		ReleaseAudio(got)
	}

	// Multi-chunk AccessUnit interleaved with Pointer and forward-compat trailing bytes.
	wantAU := &AccessUnit{Width: 640, Height: 480, Time: 999, Key: true, Data: bytes.Repeat([]byte{0x42}, 2*chunkSize+33)}
	auPayload := append(marshal(wantAU), 0xde, 0xad, 0xbe, 0xef)
	var stream []byte
	stream = appendFrame(stream, byte(TypeAccessUnit)|moreFlag, auPayload[:chunkSize])
	stream = appendFrame(stream, byte(TypePointer), marshal(&Pointer{X: 11, Y: 22, Buttons: ButtonLeft}))
	stream = appendFrame(stream, byte(TypeAccessUnit)|moreFlag, auPayload[chunkSize:2*chunkSize])
	stream = appendFrame(stream, byte(TypeAudio), append(marshal(&Audio{Time: 77, Data: []byte("opus")}), 0x99))
	stream = appendFrame(stream, byte(TypeAccessUnit), auPayload[2*chunkSize:])

	fr := newFrameReader(bytes.NewReader(stream))
	typ, payload, pre, err := fr.nextMessage()
	if err != nil || typ != TypePointer || pre != nil || len(payload) == 0 {
		t.Fatalf("expected Pointer first, got typ=%d err=%v", typ, err)
	}
	typ, _, pre, err = fr.nextMessage()
	if err != nil || typ != TypeAudio || pre == nil || string(pre.(*Audio).Data) != "opus" {
		t.Fatalf("expected Audio second, got typ=%d pre=%#v err=%v", typ, pre, err)
	}
	ReleaseAudio(pre.(*Audio))
	typ, _, pre, err = fr.nextMessage()
	if err != nil || typ != TypeAccessUnit || pre == nil {
		t.Fatalf("expected AccessUnit third, got typ=%d pre=%#v err=%v", typ, pre, err)
	}
	gotAU := pre.(*AccessUnit)
	if gotAU.Width != 640 || gotAU.Height != 480 || gotAU.Time != 999 || !gotAU.Key || !bytes.Equal(gotAU.Data, wantAU.Data) {
		t.Fatalf("interleaved AccessUnit mismatch")
	}
	ReleaseAccessUnit(gotAU)

	// Truncated multi-chunk AccessUnit must fail with short error.
	shortAU := marshal(&AccessUnit{Width: 100, Height: 100, Time: 1, Key: true, Data: make([]byte, chunkSize+100)})
	var trunc []byte
	trunc = appendFrame(trunc, byte(TypeAccessUnit)|moreFlag, shortAU[:chunkSize])
	trunc = appendFrame(trunc, byte(TypeAccessUnit), shortAU[chunkSize:chunkSize+10])
	if _, _, _, err := newFrameReader(bytes.NewReader(trunc)).nextMessage(); err == nil {
		t.Fatal("expected error for truncated multi-chunk AccessUnit")
	}
}

func TestConnFastPathControlAndBufferedPooledParity(t *testing.T) {
	a, b := newTestConnPair(t)

	// Exercise all stack-encoded control fast paths and Audio over live Conn.
	sent := []Message{
		&Pointer{X: -12, Y: 345, Buttons: ButtonLeft | ButtonRight},
		&PointerDelta{DX: -7, DY: 9, Buttons: ButtonMiddle},
		&CursorPosition{X: 640, Y: 480, Visible: true},
		&CursorPosition{X: 1, Y: 2, Visible: false},
		&Key{Usage: 0x04, Down: true},
		&Key{Usage: 0x28, Down: false},
		&Wheel{DX: -120, DY: 240},
		&KeyframeRequest{},
		&SAS{},
		&Audio{Time: 123456789, Data: bytes.Repeat([]byte{0x5a, 0xa5}, 80)},
		&Audio{Time: 123456790, Data: nil},
	}
	for _, m := range sent {
		if au, ok := m.(*Audio); ok {
			a.SendAudio(au)
		} else if err := a.Send(m); err != nil {
			t.Fatalf("Send(%T): %v", m, err)
		}
		got, err := b.Receive()
		if err != nil {
			t.Fatalf("Receive(%T): %v", m, err)
		}
		if !bytes.Equal(marshal(got), marshal(m)) {
			t.Fatalf("round-trip %T mismatch: got %#v want %#v", m, got, m)
		}
		if au, ok := got.(*Audio); ok {
			ReleaseAudio(au)
		}
	}

	// Exercise single-Peek buffered fast path in frameReader.nextMessage for
	// Audio, FileData, and single-chunk & multi-chunk AccessUnit, including
	// forward-compat trailing bytes and short-message errors.
	var stream []byte
	wantAudio := &Audio{Time: 42, Data: []byte("opus-frame")}
	wantFD := &FileData{ID: 7, Data: bytes.Repeat([]byte{0x33}, 500)}
	wantSingleAU := &AccessUnit{Width: 320, Height: 240, Time: 99, Key: true, Data: bytes.Repeat([]byte{0x77}, 300)}
	wantMultiAU := &AccessUnit{Width: 1920, Height: 1080, Time: 100, Key: false, Data: bytes.Repeat([]byte{0x99}, 2*chunkSize+11)}
	// Prepend a non-aliasing message so bufio.Reader fills its 64 KiB buffer
	// before reading Audio/FileData/AccessUnit, forcing the single-Peek path.
	stream = appendFrames(stream, TypeKey, marshal(&Key{Usage: 0x05, Down: true}))
	stream = appendFrame(stream, byte(TypeAudio), append(marshal(wantAudio), 0xee))
	stream = appendFrame(stream, byte(TypeFileData), append(marshal(wantFD), 0xdd))
	stream = appendFrame(stream, byte(TypeAccessUnit), append(marshal(wantSingleAU), 0xcc))
	stream = appendFrames(stream, TypeAccessUnit, marshal(wantMultiAU))

	fr := newFrameReader(bytes.NewReader(stream))
	typ, payload, pre, err := fr.nextMessage()
	if err != nil || typ != TypeKey || pre != nil || len(payload) != 3 {
		t.Fatalf("key: typ=%d len=%d err=%v", typ, len(payload), err)
	}
	typ, _, pre, err = fr.nextMessage()
	if err != nil || typ != TypeAudio || pre == nil {
		t.Fatalf("buffered audio: typ=%d err=%v", typ, err)
	}
	gotAudio := pre.(*Audio)
	if gotAudio.Time != wantAudio.Time || !bytes.Equal(gotAudio.Data, wantAudio.Data) {
		t.Fatalf("buffered audio mismatch: %+v", gotAudio)
	}
	ReleaseAudio(gotAudio)

	typ, _, pre, err = fr.nextMessage()
	if err != nil || typ != TypeFileData || pre == nil {
		t.Fatalf("buffered FileData: typ=%d err=%v", typ, err)
	}
	gotFD := pre.(*FileData)
	if gotFD.ID != wantFD.ID || !bytes.Equal(gotFD.Data, wantFD.Data) {
		t.Fatalf("buffered FileData mismatch: %+v", gotFD)
	}
	ReleaseFileData(gotFD)

	typ, _, pre, err = fr.nextMessage()
	if err != nil || typ != TypeAccessUnit || pre == nil {
		t.Fatalf("buffered single AU: typ=%d err=%v", typ, err)
	}
	gotSingleAU := pre.(*AccessUnit)
	if gotSingleAU.Width != wantSingleAU.Width || gotSingleAU.Time != wantSingleAU.Time || !gotSingleAU.Key || !bytes.Equal(gotSingleAU.Data, wantSingleAU.Data) {
		t.Fatalf("buffered single AU mismatch")
	}
	ReleaseAccessUnit(gotSingleAU)

	typ, _, pre, err = fr.nextMessage()
	if err != nil || typ != TypeAccessUnit || pre == nil {
		t.Fatalf("buffered multi AU: typ=%d err=%v", typ, err)
	}
	gotMultiAU := pre.(*AccessUnit)
	if gotMultiAU.Width != wantMultiAU.Width || gotMultiAU.Time != wantMultiAU.Time || gotMultiAU.Key || !bytes.Equal(gotMultiAU.Data, wantMultiAU.Data) {
		t.Fatalf("buffered multi AU mismatch")
	}
	ReleaseAccessUnit(gotMultiAU)

	// Malformed buffered Audio / FileData / AccessUnit payloads must fail.
	for _, bad := range []struct {
		name string
		typ  Type
		body []byte
	}{
		{"short_audio", TypeAudio, []byte{0, 0, 0, 0, 0, 0, 0, 1, 50, 'a'}},
		{"short_filedata", TypeFileData, []byte{0, 0, 0, 1, 50, 'a'}},
		{"short_au", TypeAccessUnit, append(make([]byte, 17), 50, 'a')},
	} {
		var bs []byte
		bs = appendFrames(bs, TypeKey, marshal(&Key{Usage: 1, Down: true}))
		bs = appendFrame(bs, byte(bad.typ), bad.body)
		r := newFrameReader(bytes.NewReader(bs))
		if _, _, _, err := r.nextMessage(); err != nil {
			t.Fatalf("%s prime: %v", bad.name, err)
		}
		if _, _, _, err := r.nextMessage(); err == nil {
			t.Fatalf("%s: expected error", bad.name)
		}
	}
}

func newTestConnPair(t *testing.T) (*Conn, *Conn) {
	t.Helper()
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
		t.Fatal(err)
	}
	c2 := <-done
	t.Cleanup(func() {
		c1.Close("test")
		c2.Close("test")
	})
	return c1, c2
}
