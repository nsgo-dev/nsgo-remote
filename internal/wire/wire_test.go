package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fast heartbeats keep the timeout tests short.
var fast = Heartbeats{Interval: 10 * time.Millisecond, Timeout: 100 * time.Millisecond}

// open returns two ends of a session over an in-memory pipe.
func open(t *testing.T, hb Heartbeats) (client, server *Conn) {
	t.Helper()
	a, b := net.Pipe()
	type result struct {
		c   *Conn
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, _, err := Open(b, Hello{Codecs: []string{"h264"}}, hb)
		done <- result{c, err}
	}()
	client, _, err := Open(a, Hello{Codecs: []string{"h264"}}, hb)
	if err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	t.Cleanup(func() { client.Close("test"); r.c.Close("test") })
	return client, r.c
}

func everyMessage() []Message {
	return []Message{
		&Hello{MinVersion: 1, MaxVersion: 1, Codecs: []string{"h264", "hevc"}, View: View{Width: 2560, Height: 1600, Scale: 2}, Capabilities: CapPointerDelta | CapClipboard | CapFiles | CapReadOnly},
		&Bye{Reason: "closed"},
		&Heartbeat{Time: 3, Echo: 2, Held: 1},
		&View{Width: 1920, Height: 1080, Scale: 1.25},
		&Limits{NoInput: true},
		&Limits{NoResize: true},
		&AccessUnit{Width: 1920, Height: 1080, Time: -7, Key: true, Data: bytes.Repeat([]byte{1, 2, 3}, 3*chunkSize)},
		&KeyframeRequest{},
		&CursorShape{Width: 2, Height: 1, HotX: 1, HotY: 0, Pixels: []byte{1, 2, 3, 4, 5, 6, 7, 8}},
		&CursorPosition{X: -4, Y: 9, Visible: true},
		&Key{Usage: 0x04, Down: true},
		&Text{Text: "你好"},
		&Pointer{X: 10, Y: -20, Buttons: ButtonLeft | ButtonForward},
		&Wheel{DX: -60, DY: 240},
		&SAS{},
		&AuthRequest{NeedUsername: true, Message: "Authentication failed"},
		&AuthResponse{Username: "alice", Password: "secret"},
		&PointerDelta{DX: -3, DY: 70000, Buttons: ButtonRight},
		&Clipboard{Text: "剪贴板", PNG: bytes.Repeat([]byte{9}, 2*chunkSize), Skipped: 300 << 20},
		&FileStart{ID: 7, Kind: FileClipboard, Total: 1 << 33, Count: 3},
		&FileEntry{ID: 7, Path: "dir/文件.txt", Size: 12, Mode: 0o755, ModTime: -1},
		&FileEntry{ID: 7, Path: "dir", Dir: true},
		&FileData{ID: 7, Data: []byte("hello")},
		&FileEnd{ID: 7, Error: "canceled"},
		&FileResult{ID: 7},
		&DisplayList{Displays: []DisplayInfo{
			{ID: "37D8832A-2D66-02CA-B9F7-8F30A301B230", Name: "Studio Display", Width: 5120, Height: 2880, Scale: 2, Primary: true},
			{ID: "HDMI-A-1", Name: "显示器", X: 5120, Y: -400, Width: 1920, Height: 1080, Scale: 1},
		}, Shown: AllDisplays},
		&DisplayList{Displays: []DisplayInfo{}, Shown: ""},
		&SelectDisplay{ID: "HDMI-A-1"},
		&PreferSharp{On: true},
		&SaveData{On: true},
		&PrivacyScreen{On: true},
		&PrivacyScreenState{State: PrivacyUnavailable, Reason: "no display"},
		&Audio{Time: 1_234_567_890, Data: []byte{0xfc, 0xff, 0xfe}},
		&Audio{Time: -1, Data: []byte{}},
	}
}

func TestMessagesRoundTrip(t *testing.T) {
	var stream []byte
	for _, m := range everyMessage() {
		stream = appendFrames(stream, m.Type(), marshal(m))
	}
	r := newFrameReader(bytes.NewReader(stream))
	for _, want := range everyMessage() {
		typ, payload, err := r.next()
		if err != nil {
			t.Fatal(err)
		}
		got, err := unmarshal(typ, payload)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%T: got %+v, want %+v", want, got, want)
		}
	}
	if _, _, err := r.next(); err != io.EOF {
		t.Errorf("after the last message: %v, want EOF", err)
	}
}

func TestDecodeLaterAndShortMessages(t *testing.T) {
	payload := append(marshal(&Key{Usage: 5, Down: true}), 0xff, 0xff)
	m, err := unmarshal(TypeKey, payload)
	if err != nil || *m.(*Key) != (Key{Usage: 5, Down: true}) {
		t.Errorf("a key with fields of a later version: %+v, %v", m, err)
	}
	if _, err := unmarshal(TypeKey, payload[:2]); err == nil {
		t.Error("a short key decoded")
	}
	if _, err := unmarshal(200, nil); err != errUnknownType {
		t.Errorf("an unknown type: %v", err)
	}
}

func TestSASTypeBackwardCompatible(t *testing.T) {
	if TypeWheel != 12 || TypeSAS != 13 || TypeAuthRequest != 14 || TypeAuthResponse != 15 {
		t.Fatalf("types Wheel=%d SAS=%d AuthRequest=%d AuthResponse=%d, want 12, 13, 14, 15",
			TypeWheel, TypeSAS, TypeAuthRequest, TypeAuthResponse)
	}
	if payload := marshal(&SAS{}); len(payload) != 0 {
		t.Errorf("marshal(SAS) = %x, want empty payload", payload)
	}
	m, err := unmarshal(TypeSAS, nil)
	if err != nil {
		t.Fatalf("unmarshal(TypeSAS): %v", err)
	}
	if _, ok := m.(*SAS); !ok {
		t.Fatalf("unmarshal(TypeSAS) = %T, want *SAS", m)
	}
}

func TestHelloCapabilitiesCompatible(t *testing.T) {
	if TypePointerDelta != 16 {
		t.Fatalf("TypePointerDelta = %d, want 16", TypePointerDelta)
	}
	// A hello of a build before capabilities ends after its view.
	old := &Hello{MinVersion: 1, MaxVersion: 1, Codecs: []string{"h264"}, View: View{Width: 8, Height: 6, Scale: 1}}
	payload := marshal(old)
	payload = payload[:len(payload)-1]
	m, err := unmarshal(TypeHello, payload)
	if err != nil {
		t.Fatalf("a hello without capabilities: %v", err)
	}
	if !reflect.DeepEqual(m, old) {
		t.Errorf("a hello without capabilities: %+v, want %+v", m, old)
	}
	// What an older build reads of a newer hello: everything up to the view,
	// ignoring the capabilities after it.
	cut := marshal(&Hello{MinVersion: 1, MaxVersion: 1, Codecs: []string{"h264"}, Capabilities: CapPointerDelta})
	if cut[len(cut)-1] != byte(CapPointerDelta) {
		t.Errorf("capabilities do not follow the view: %x", cut)
	}
}

func TestLimitsCompatible(t *testing.T) {
	if TypeLimits != 60 || CapLimits != 1<<18 {
		t.Fatalf("Limits=%d CapLimits=%#x, want 60, 1<<18", TypeLimits, CapLimits)
	}
}

func TestDisplaysCompatible(t *testing.T) {
	if TypeDisplayList != 48 || TypeSelectDisplay != 49 || CapDisplays != 1<<12 {
		t.Fatalf("DisplayList=%d SelectDisplay=%d CapDisplays=%#x, want 48, 49, 1<<12", TypeDisplayList, TypeSelectDisplay, CapDisplays)
	}
	// A count no payload could hold fails rather than allocating it.
	huge := binary.AppendUvarint(nil, 1<<40)
	if _, err := unmarshal(TypeDisplayList, huge); err == nil {
		t.Error("a display list claiming 2^40 displays decoded")
	}
	// A peer from before displays skips both messages and goes on.
	client, server := open(t, fast)
	server.Send(&DisplayList{Displays: []DisplayInfo{{ID: "a"}}, Shown: "a"})
	server.Send(&Text{Text: "after"})
	if m, err := client.Receive(); err != nil {
		t.Fatal(err)
	} else if _, ok := m.(*DisplayList); !ok {
		t.Fatalf("got %T, want the display list", m)
	}
	old := newFrameReader(bytes.NewReader(appendFrames(appendFrames(nil, TypeSelectDisplay, marshal(&SelectDisplay{ID: "a"})), TypeText, marshal(&Text{Text: "after"}))))
	for {
		typ, payload, err := old.next()
		if err != nil {
			t.Fatal(err)
		}
		if typ == TypeSelectDisplay {
			continue // a build without it would find no message and skip it
		}
		if m, _ := unmarshal(typ, payload); m.(*Text).Text != "after" {
			t.Errorf("after the skipped message: %+v", m)
		}
		break
	}
}

func TestSendQueueReplacesDisplayList(t *testing.T) {
	q := newSendQueue()
	q.push(&DisplayList{Shown: "a"})
	q.push(&Key{Usage: 4})
	q.push(&DisplayList{Shown: "b"})
	if m := q.pop(true, true); m.(*DisplayList).Shown != "b" {
		t.Errorf("first: %+v, want the newer list in the older one's place", m)
	}
	if m := q.pop(true, true); m.Type() != TypeKey {
		t.Errorf("second: %+v", m)
	}
	if m := q.pop(true, true); m != nil {
		t.Errorf("third: %+v", m)
	}
}

func TestFrameLimits(t *testing.T) {
	huge := binary.BigEndian.AppendUint32([]byte{byte(TypeAccessUnit)}, maxFrame+1)
	if _, _, err := newFrameReader(bytes.NewReader(huge)).next(); !errors.Is(err, errTooLarge) {
		t.Errorf("a frame over the limit: %v", err)
	}
	cut := appendFrame(nil, byte(TypeText), []byte("abc"))
	if _, _, err := newFrameReader(bytes.NewReader(cut[:6])).next(); err != io.ErrUnexpectedEOF {
		t.Errorf("a frame cut short: %v", err)
	}
}

func TestHandshake(t *testing.T) {
	a, b := net.Pipe()
	type result struct {
		c      *Conn
		remote *Hello
		err    error
	}
	done := make(chan result, 1)
	go func() {
		c, remote, err := Open(b, Hello{Codecs: []string{"hevc", "h264"}, Capabilities: CapPointerDelta}, fast)
		done <- result{c, remote, err}
	}()
	client, remote, err := Open(a, Hello{Codecs: []string{"h264"}, View: View{Width: 800, Height: 600, Scale: 2}}, fast)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close("done")
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer r.c.Close("done")
	if client.Version() != MaxVersion || r.c.Version() != MaxVersion {
		t.Errorf("versions %d and %d, want %d", client.Version(), r.c.Version(), MaxVersion)
	}
	if want := []string{"hevc", "h264"}; !reflect.DeepEqual(remote.Codecs, want) {
		t.Errorf("the client heard codecs %q, want %q", remote.Codecs, want)
	}
	if want := (View{Width: 800, Height: 600, Scale: 2}); r.remote.View != want {
		t.Errorf("the server heard view %+v, want %+v", r.remote.View, want)
	}
	if remote.Capabilities != CapPointerDelta || r.remote.Capabilities != 0 {
		t.Errorf("capabilities heard %b and %b, want %b and 0", remote.Capabilities, r.remote.Capabilities, CapPointerDelta)
	}
	if c, ok := ChooseCodec(remote.Codecs, r.remote.Codecs); !ok || c != "h264" {
		t.Errorf("ChooseCodec = %q, %v; want h264", c, ok)
	}
	if _, ok := ChooseCodec([]string{"av1"}, []string{"h264"}); ok {
		t.Error("ChooseCodec found a codec in common where there is none")
	}
}

func TestHandshakeUnsupportedVersion(t *testing.T) {
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() {
		_, _, err := Open(a, Hello{}, fast)
		done <- err
	}()
	// A later version's hello, whose fields after the versions this build
	// cannot read.
	future := binary.BigEndian.AppendUint16([]byte(magic), 7)
	future = binary.BigEndian.AppendUint16(future, 9)
	future = append(future, "fields of version 7"...)
	go b.Write(appendFrames(nil, TypeHello, future))

	r := newFrameReader(b)
	if typ, _, err := r.next(); err != nil || typ != TypeHello {
		t.Fatalf("first frame: type %d, %v; want the hello", typ, err)
	}
	typ, payload, err := r.next()
	if err != nil || typ != TypeBye {
		t.Fatalf("second frame: type %d, %v; want a bye", typ, err)
	}
	m, _ := unmarshal(typ, payload)
	if reason := m.(*Bye).Reason; !strings.Contains(reason, "version") {
		t.Errorf("the bye says %q, want why", reason)
	}
	b.Close()
	var verr *VersionError
	if err := <-done; !errors.As(err, &verr) || verr.Remote != [2]uint16{7, 9} {
		t.Errorf("Open: %v, want a *VersionError for 7 to 9", err)
	}
}

func TestHandshakeVersionErrorBothEnds(t *testing.T) {
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() {
		// An end that speaks only an older version than this build.
		c := newFrameReader(b)
		old := binary.BigEndian.AppendUint16([]byte(magic), 0)
		old = binary.BigEndian.AppendUint16(old, 0)
		go b.Write(appendFrames(nil, TypeHello, old))
		c.next()
		_, _, err := c.next()
		done <- err
		b.Close()
	}()
	var verr *VersionError
	if _, _, err := Open(a, Hello{}, fast); !errors.As(err, &verr) {
		t.Errorf("Open: %v, want a *VersionError", err)
	}
	if err := <-done; err != nil {
		t.Errorf("the older end did not read the bye: %v", err)
	}
}

func TestHandshakeNotNSGoRemote(t *testing.T) {
	a, b := net.Pipe()
	go b.Write(appendFrames(nil, TypeHello, []byte("SSH-2.0-OpenSSH")))
	go io.Copy(io.Discard, b)
	if _, _, err := Open(a, Hello{}, fast); err != errNotHello {
		t.Errorf("Open: %v, want %v", err, errNotHello)
	}
}

func TestHandshakeTimeout(t *testing.T) {
	a, b := net.Pipe()
	go io.Copy(io.Discard, b)
	if _, _, err := Open(a, Hello{}, fast); err != ErrTimeout {
		t.Errorf("Open: %v, want %v", err, ErrTimeout)
	}
}

func TestRefuse(t *testing.T) {
	a, b := net.Pipe()
	go func() {
		go io.Copy(io.Discard, b)
		Refuse(b, "busy")
	}()
	var cerr *ClosedError
	if _, _, err := Open(a, Hello{}, fast); !errors.As(err, &cerr) || cerr.Reason != "busy" {
		t.Errorf("Open: %v, want a *ClosedError saying busy", err)
	}
}

func TestConnRoundTrip(t *testing.T) {
	client, server := open(t, DefaultHeartbeats)
	for _, m := range everyMessage()[1:] {
		if m.Type() == TypeBye || m.Type() == TypeHeartbeat {
			continue
		}
		if au, ok := m.(*AccessUnit); ok {
			server.SendPicture(au)
		} else if err := server.Send(m); err != nil {
			t.Fatal(err)
		}
		got, err := client.Receive()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, m) {
			t.Errorf("%T: got %+v, want %+v", m, got, m)
		}
	}
}

func TestConnSkipsUnknownTypes(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	go func() {
		var s []byte
		s = appendFrames(s, 200, []byte("from a later version"))
		s = appendFrames(s, TypeText, marshal(&Text{Text: "a"}))
		b.Write(s)
		io.Copy(io.Discard, b)
	}()
	if m, err := c.Receive(); err != nil || m.(*Text).Text != "a" {
		t.Errorf("Receive = %+v, %v; want the text after the unknown type", m, err)
	}
}

func TestClose(t *testing.T) {
	client, server := open(t, DefaultHeartbeats)
	go client.Close("the user left")
	var cerr *ClosedError
	if _, err := server.Receive(); !errors.As(err, &cerr) || cerr.Reason != "the user left" {
		t.Errorf("Receive: %v, want the reason", err)
	}
	<-client.Done()
	if client.Err() != ErrClosed {
		t.Errorf("the closed end: %v, want %v", client.Err(), ErrClosed)
	}
	if err := client.Send(&Key{}); err != ErrClosed {
		t.Errorf("Send after Close: %v", err)
	}
}

func TestStreamError(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	go func() {
		b.Write(appendFrame(nil, byte(TypeText), []byte{9})[:3])
		b.Close()
	}()
	if _, err := c.Receive(); err != io.ErrUnexpectedEOF {
		t.Errorf("Receive: %v, want %v", err, io.ErrUnexpectedEOF)
	}
	if c.Err() != io.ErrUnexpectedEOF {
		t.Errorf("Err: %v", c.Err())
	}
}

func TestMissedHeartbeats(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), fast, 1)
	defer c.Close("done")
	go io.Copy(io.Discard, b) // takes the heartbeats, sends none
	start := time.Now()
	if _, err := c.Receive(); err != ErrTimeout {
		t.Errorf("Receive: %v, want %v", err, ErrTimeout)
	}
	if d := time.Since(start); d < fast.Timeout {
		t.Errorf("ended after %v, before the timeout", d)
	}
}

func TestHeartbeatsKeepAliveAndMeasure(t *testing.T) {
	client, server := open(t, fast)
	go func() {
		for {
			if _, err := server.Receive(); err != nil {
				return
			}
		}
	}()
	go func() {
		for {
			if _, err := client.Receive(); err != nil {
				return
			}
		}
	}()
	time.Sleep(3 * fast.Timeout)
	if client.Err() != nil || server.Err() != nil {
		t.Fatalf("ended while beating: %v, %v", client.Err(), server.Err())
	}
	if client.RTT() <= 0 || server.RTT() <= 0 {
		t.Errorf("round trips %v and %v, want both measured", client.RTT(), server.RTT())
	}
}

func TestRTT(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	defer b.Close()
	sent := c.now() - int64(50*time.Millisecond)
	c.heartbeat(&Heartbeat{Time: 1, Echo: sent, Held: int64(30 * time.Millisecond)})
	if rtt := c.RTT(); rtt < 20*time.Millisecond || rtt > 30*time.Millisecond {
		t.Errorf("RTT = %v, want about 20ms: 50ms since sending less the 30ms held", rtt)
	}
	c.heartbeat(&Heartbeat{Time: 2})
	if st := c.Stats(); st.RTTs != 1 || st.RTT != c.RTT() {
		t.Errorf("Stats %+v, want the one round trip measured", st)
	}
}

// TestStats writes pictures to a reader that pauses 10 ms after each chunk:
// the counters show what was written, how long the stream took and held
// each, and what was dropped meanwhile.
func TestStats(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	defer b.Close()
	if st := c.Stats(); st != (Stats{}) {
		t.Errorf("Stats %+v before anything was sent", st)
	}
	const pace = 10 * time.Millisecond
	started := make(chan struct{})
	go func() {
		for first := true; ; first = false {
			var h [headerSize]byte
			if _, err := io.ReadFull(b, h[:]); err != nil {
				return
			}
			if _, err := io.CopyN(io.Discard, b, int64(binary.BigEndian.Uint32(h[1:]))); err != nil {
				return
			}
			if first {
				close(started)
			}
			time.Sleep(pace)
		}
	}()
	unit := func() *AccessUnit { return &AccessUnit{Key: true, Data: make([]byte, 4*chunkSize)} }
	size := uint64(len(appendFrames(nil, TypeAccessUnit, marshal(unit()))))
	c.SendPicture(unit())
	<-started
	// While the first is written, a second waits and a third replaces it.
	c.SendPicture(unit())
	if d := c.SendPicture(unit()); d != 1 {
		t.Fatalf("dropped %d, want the waiting picture", d)
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.Stats().Pictures < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	st := c.Stats()
	if st.Pictures != 2 || st.Bytes != 2*size || st.Dropped != 1 {
		t.Errorf("Stats %+v, want two pictures of %d bytes written and one dropped", st, size)
	}
	// Each picture's last three chunks waited on the reader.
	if st.Busy < 2*3*pace {
		t.Errorf("busy %v, want at least %v", st.Busy, 2*3*pace)
	}
	// The third also waited for the first.
	if st.Delay < st.Busy+3*pace {
		t.Errorf("delay %v, want the busy %v and the wait for the first", st.Delay, st.Busy)
	}
}

func TestPeerClock(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	defer b.Close()
	if _, ok := c.PeerClock(); ok {
		t.Error("PeerClock ok before any heartbeat")
	}
	sent := c.now() - int64(50*time.Millisecond)
	peer := int64(time.Hour)
	c.heartbeat(&Heartbeat{Time: peer, Echo: sent, Held: int64(30 * time.Millisecond)})
	clock, ok := c.PeerClock()
	// The heartbeat left the peer half the 20ms round trip ago.
	if d := time.Duration(clock - peer); !ok || d < 10*time.Millisecond || d > 20*time.Millisecond {
		t.Errorf("PeerClock = %v past the heartbeat, %v; want about 10ms", d, ok)
	}
}

func TestHeartbeatEchoes(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), fast, 1)
	defer c.Close("done")
	go b.Write(appendFrames(nil, TypeHeartbeat, marshal(&Heartbeat{Time: 12345})))
	go c.Receive()
	r := newFrameReader(b)
	for {
		typ, payload, err := r.next()
		if err != nil {
			t.Fatal(err)
		}
		m, _ := unmarshal(typ, payload)
		if hb := m.(*Heartbeat); hb.Echo == 12345 {
			if hb.Held <= 0 || hb.Time <= 0 {
				t.Errorf("echo %+v, want its clock and the time held", hb)
			}
			return
		}
	}
}

func TestSendQueueOrder(t *testing.T) {
	q := newSendQueue()
	q.pushPicture(&AccessUnit{Key: true, Time: 1}, 0)
	q.push(&Key{Usage: 4, Down: true})
	q.push(&Text{Text: "a"})
	want := []Type{TypeKey, TypeText, TypeAccessUnit}
	for _, w := range want {
		if m := q.pop(true, true); m == nil || m.Type() != w {
			t.Fatalf("popped %v, want type %d", m, w)
		}
	}
	if m := q.pop(true, true); m != nil {
		t.Errorf("popped %v from an empty queue", m)
	}
	q.push(&Key{})
	q.pushBye(&Bye{})
	if m := q.pop(true, true); m.Type() != TypeBye {
		t.Errorf("popped %v, want the bye first", m)
	}
}

func TestSendQueueReplacesPictures(t *testing.T) {
	q := newSendQueue()
	if d := q.pushPicture(&AccessUnit{Key: true, Time: 1}, 0); d != 0 {
		t.Errorf("first picture dropped %d", d)
	}
	// A newer unit replaces the waiting one; one that is not a keyframe
	// references it, so it goes too.
	if d := q.pushPicture(&AccessUnit{Time: 2}, 0); d != 2 {
		t.Errorf("replacing with a delta dropped %d, want 2", d)
	}
	if d := q.pushPicture(&AccessUnit{Time: 3}, 0); d != 1 {
		t.Errorf("a delta after a drop dropped %d, want 1", d)
	}
	if m := q.pop(true, true); m != nil {
		t.Errorf("popped %+v; no unit after a drop should go before a keyframe", m)
	}
	if d := q.pushPicture(&AccessUnit{Key: true, Time: 4}, 0); d != 0 {
		t.Errorf("the keyframe after a drop dropped %d", d)
	}
	if d := q.pushPicture(&AccessUnit{Key: true, Time: 5}, 0); d != 1 {
		t.Errorf("a keyframe replacing one dropped %d, want 1", d)
	}
	if m := q.pop(false, true); m != nil {
		t.Errorf("popped %+v without asking for a picture", m)
	}
	if au := q.pop(true, true).(*AccessUnit); au.Time != 5 {
		t.Errorf("popped unit %d, want the newest, 5", au.Time)
	}
	if d := q.pushPicture(&AccessUnit{Time: 6}, 0); d != 0 {
		t.Errorf("a delta after the keyframe went out dropped %d", d)
	}
}

func TestSendQueueCoalesces(t *testing.T) {
	q := newSendQueue()
	q.push(&CursorPosition{X: 1})
	q.push(&Pointer{X: 1})
	q.push(&Pointer{X: 2})
	q.push(&Pointer{X: 3, Buttons: ButtonLeft})
	q.push(&CursorPosition{X: 2})
	for _, h := range []int64{1, 2, 3} {
		q.push(&Heartbeat{Time: h})
	}
	q.push(&Pointer{X: 3})
	want := []Message{&CursorPosition{X: 2}, &Pointer{X: 2}, &Pointer{X: 3, Buttons: ButtonLeft}, &Heartbeat{Time: 3}, &Pointer{X: 3}}
	for _, w := range want {
		if m := q.pop(true, true); !reflect.DeepEqual(m, w) {
			t.Errorf("popped %+v, want %+v", m, w)
		}
	}
	// A press and a release stay where they are; the moves between them merge.
	for x := range int32(3) {
		q.push(&Pointer{X: x, Buttons: ButtonLeft})
	}
	q.push(&Pointer{X: 3, Buttons: ButtonLeft})
	q.push(&Pointer{X: 3})
	q.push(&Pointer{X: 4})
	want = []Message{&Pointer{X: 0, Buttons: ButtonLeft}, &Pointer{X: 3, Buttons: ButtonLeft}, &Pointer{X: 3}, &Pointer{X: 4}}
	for i, w := range want {
		if m := q.pop(true, true); !reflect.DeepEqual(m, w) {
			t.Errorf("popped %+v as %d, want %+v", m, i, w)
		}
	}
	// Deltas with the same buttons add up; a button change, a move or a key
	// between them keeps them apart and in order.
	q.push(&PointerDelta{DX: 1, DY: -2})
	q.push(&PointerDelta{DX: 3, DY: -4})
	q.push(&PointerDelta{DX: 5, Buttons: ButtonRight})
	q.push(&PointerDelta{DX: 7, DY: 1, Buttons: ButtonRight})
	q.push(&Key{Usage: 4, Down: true})
	q.push(&PointerDelta{DX: 1, Buttons: ButtonRight})
	q.push(&Pointer{X: 9, Buttons: ButtonRight})
	q.push(&PointerDelta{DY: 2, Buttons: ButtonRight})
	q.push(&PointerDelta{DX: math.MaxInt32, Buttons: ButtonRight})
	q.push(&PointerDelta{})
	want = []Message{
		&PointerDelta{DX: 4, DY: -6},
		&PointerDelta{DX: 12, DY: 1, Buttons: ButtonRight},
		&Key{Usage: 4, Down: true},
		&PointerDelta{DX: 1, Buttons: ButtonRight},
		&Pointer{X: 9, Buttons: ButtonRight},
		&PointerDelta{DX: math.MaxInt32, DY: 2, Buttons: ButtonRight},
		&PointerDelta{},
	}
	for _, w := range want {
		if m := q.pop(true, true); !reflect.DeepEqual(m, w) {
			t.Errorf("popped %+v, want %+v", m, w)
		}
	}
	if m := q.pop(true, true); m != nil {
		t.Errorf("popped %+v after the last", m)
	}
	for range maxControl {
		q.push(&Key{})
	}
	if err := q.push(&Key{}); err != ErrQueueFull {
		t.Errorf("pushing past the bound: %v", err)
	}
}

func TestInputBetweenChunks(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	r := io.Reader(b)
	defer b.Close()

	c.SendPicture(&AccessUnit{Key: true, Data: make([]byte, 8*chunkSize)})
	// The writer is now blocked on the picture's first chunk.
	first := readHeader(t, r)
	if first[0] != byte(TypeAccessUnit)|moreFlag {
		t.Fatalf("first frame %x, want a chunk of the picture", first[0])
	}
	if err := c.Send(&Key{Usage: 4, Down: true}); err != nil {
		t.Fatal(err)
	}
	skip(t, r, first)
	// At most the chunk being written goes before the key.
	for i := 0; ; i++ {
		h := readHeader(t, r)
		if h[0] == byte(TypeHeartbeat) {
			skip(t, r, h)
			i--
			continue
		}
		if h[0] == byte(TypeKey) {
			if i > 1 {
				t.Errorf("the key waited for %d chunks", i)
			}
			return
		}
		if h[0]&^moreFlag != byte(TypeAccessUnit) {
			t.Fatalf("frame type %x", h[0])
		}
		if h[0]&moreFlag == 0 {
			t.Fatal("the whole picture went before the key")
		}
		skip(t, r, h)
	}
}

func readHeader(t *testing.T, r io.Reader) [headerSize]byte {
	t.Helper()
	var h [headerSize]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		t.Fatal(err)
	}
	return h
}

func skip(t *testing.T, r io.Reader, h [headerSize]byte) {
	t.Helper()
	if _, err := io.CopyN(io.Discard, r, int64(binary.BigEndian.Uint32(h[1:]))); err != nil {
		t.Fatal(err)
	}
}

func TestSlowReaderBoundsTheQueue(t *testing.T) {
	a, b := net.Pipe() // nobody reads
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	defer b.Close()
	dropped := 0
	for i := range 100 {
		dropped += c.SendPicture(&AccessUnit{Key: i%10 == 0, Data: make([]byte, 1<<20)})
		c.Send(&CursorPosition{X: int32(i)})
	}
	c.q.mu.Lock()
	control := len(c.q.control)
	c.q.mu.Unlock()
	if control > 1 {
		t.Errorf("%d control messages wait, want the cursor's latest position", control)
	}
	// One unit is being written and at most one waits.
	if dropped < 98 {
		t.Errorf("dropped %d of 100 units on a stalled stream", dropped)
	}
}

func TestReadOnlyCapabilityAndAccept(t *testing.T) {
	if CapReadOnly != 1<<14 {
		t.Fatalf("CapReadOnly = %#x, want 1<<14", CapReadOnly)
	}
	// Round-trip CapReadOnly in Hello.
	h := &Hello{MinVersion: 1, MaxVersion: 1, Codecs: []string{"h264"}, Capabilities: CapReadOnly | CapDisplays}
	got, err := unmarshal(TypeHello, marshal(h))
	if err != nil {
		t.Fatalf("unmarshal Hello with CapReadOnly: %v", err)
	}
	if !reflect.DeepEqual(got, h) {
		t.Errorf("round-trip Hello = %+v, want %+v", got, h)
	}

	// Accept admits a peer and exchanges CapReadOnly both ways.
	a, b := net.Pipe()
	type res struct {
		c      *Conn
		remote *Hello
		err    error
	}
	done := make(chan res, 1)
	go func() {
		c, remote, err := Accept(b, fast, func(r *Hello) (Hello, error) {
			return Hello{Codecs: []string{"h264"}, Capabilities: CapReadOnly}, nil
		})
		done <- res{c, remote, err}
	}()
	cli, srvHello, err := Open(a, Hello{Codecs: []string{"h264"}, Capabilities: CapReadOnly}, fast)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer cli.Close("done")
	r := <-done
	if r.err != nil {
		t.Fatalf("Accept: %v", r.err)
	}
	defer r.c.Close("done")
	if !srvHello.Capabilities.Has(CapReadOnly) || !r.remote.Capabilities.Has(CapReadOnly) {
		t.Errorf("CapReadOnly not exchanged: server=%#x client=%#x", srvHello.Capabilities, r.remote.Capabilities)
	}

	// Accept refuses a peer inside decide, delivering ClosedError to Open.
	a2, b2 := net.Pipe()
	refuseErr := errors.New("busy")
	done2 := make(chan error, 1)
	go func() {
		_, _, err := Accept(b2, fast, func(r *Hello) (Hello, error) {
			return Hello{}, refuseErr
		})
		done2 <- err
	}()
	_, _, err = Open(a2, Hello{Codecs: []string{"h264"}}, fast)
	var closed *ClosedError
	if !errors.As(err, &closed) || closed.Reason != refuseErr.Error() {
		t.Errorf("Open after Accept refusal: %v, want ClosedError(%q)", err, refuseErr.Error())
	}
	if err := <-done2; err != refuseErr {
		t.Errorf("Accept refusal error = %v, want %v", err, refuseErr)
	}
}
