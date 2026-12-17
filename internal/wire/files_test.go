package wire

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func TestHelloFileCapabilitiesCompatible(t *testing.T) {
	old := &Hello{MinVersion: 1, MaxVersion: 1, Codecs: []string{"h264"}, View: View{Width: 1, Height: 2, Scale: 1}}
	payload := marshal(old)
	// A peer from before capabilities ends its Hello at the view.
	m, err := unmarshal(TypeHello, payload[:len(payload)-1])
	if err != nil {
		t.Fatal(err)
	}
	if h := m.(*Hello); h.Capabilities != 0 || h.View != old.View {
		t.Errorf("an old hello decoded as %+v", h)
	}
	m, err = unmarshal(TypeHello, marshal(&Hello{MinVersion: 1, MaxVersion: 1, Capabilities: CapFiles}))
	if err != nil {
		t.Fatal(err)
	}
	if caps := m.(*Hello).Capabilities; !caps.Has(CapFiles) || caps.Has(CapClipboard) {
		t.Errorf("caps %b", caps)
	}
}

func TestFileTypesStayApart(t *testing.T) {
	if TypeClipboard != 32 || TypeFileResult != 37 {
		t.Errorf("Clipboard=%d FileResult=%d, want 32 and 37", TypeClipboard, TypeFileResult)
	}
	if isBulk(TypeFileResult) || isBulk(TypeKey) || !isBulk(TypeFileData) || !isBulk(TypeClipboard) {
		t.Error("the bulk lane holds the wrong types")
	}
	if n := len(marshal(&FileData{ID: 1 << 31, Data: make([]byte, MaxFileData)})); n > chunkSize {
		t.Errorf("a full FileData is %d bytes, over one frame", n)
	}
}

func TestSendBulkWaitsForRoom(t *testing.T) {
	a, b := net.Pipe() // nobody reads until the test does
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	defer b.Close()
	if err := c.SendBulk(context.Background(), &Key{}); err == nil {
		t.Error("a key went to the bulk lane")
	}
	// The writer's buffer takes four frames and blocks on the fifth;
	// maxBulk more wait.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	sent := 0
	for ; sent < 20; sent++ {
		if err := c.SendBulk(ctx, &FileData{ID: 1, Data: make([]byte, MaxFileData)}); err != nil {
			break
		}
	}
	if sent > maxBulk+5 {
		t.Errorf("%d bulk messages went into a stalled stream", sent)
	}
	if ctx.Err() == nil {
		t.Error("SendBulk returned before its context ended")
	}
	// Reading makes room.
	go io.Copy(io.Discard, b)
	if err := c.SendBulk(context.Background(), &FileEnd{ID: 1}); err != nil {
		t.Fatal(err)
	}
}

// frames reads frame headers from r, skipping payloads, and sends their
// types until r fails.
func frameTypes(t *testing.T, r io.Reader) <-chan byte {
	ch := make(chan byte, 4096)
	go func() {
		defer close(ch)
		var h [headerSize]byte
		for {
			if _, err := io.ReadFull(r, h[:]); err != nil {
				return
			}
			n := int64(h[1])<<24 | int64(h[2])<<16 | int64(h[3])<<8 | int64(h[4])
			if _, err := io.CopyN(io.Discard, r, n); err != nil {
				return
			}
			if Type(h[0]&^moreFlag) != TypeHeartbeat {
				ch <- h[0]
			}
		}
	}()
	return ch
}

func TestBulkGoesLastButIsNotStarved(t *testing.T) {
	a, b := net.Pipe()
	c := newConn(a, newFrameReader(a), DefaultHeartbeats, 1)
	defer c.Close("done")
	defer b.Close()

	// Block the writer on a picture's first frame, then queue bulk, a key
	// and more pictures behind it.
	c.SendPicture(&AccessUnit{Key: true, Data: make([]byte, 4*chunkSize)})
	time.Sleep(20 * time.Millisecond)
	done := make(chan error, 1)
	go func() {
		for range 3 {
			if err := c.SendBulk(context.Background(), &FileData{ID: 1, Data: make([]byte, MaxFileData)}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	time.Sleep(20 * time.Millisecond)
	c.Send(&Key{Usage: 4, Down: true})

	types := frameTypes(t, b)
	first := <-types // the frame the writer was blocked on
	if Type(first&^moreFlag) != TypeAccessUnit {
		t.Fatalf("first frame type %x", first)
	}
	if got := <-types; Type(got) != TypeKey {
		t.Fatalf("frame after the blocked picture frame is %x, want the key", got)
	}
	// The rest of the picture goes before bulk, then a bulk frame gets its
	// turn ahead of the next picture.
	c.SendPicture(&AccessUnit{Key: true, Data: make([]byte, chunkSize)})
	var order []Type
	for len(order) < 6 {
		select {
		case h := <-types:
			order = append(order, Type(h&^moreFlag))
		case <-time.After(time.Second):
			t.Fatalf("frames stopped after %v", order)
		}
	}
	bulkAt, pictures := -1, 0
	for i, typ := range order {
		if typ == TypeFileData && bulkAt < 0 {
			bulkAt = i
		}
		if typ == TypeAccessUnit && bulkAt < 0 {
			pictures++
		}
	}
	if bulkAt < 0 || pictures > 4 {
		t.Errorf("frames %v: bulk starved behind pictures", order)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestFileSizesOver4GB(t *testing.T) {
	const big = 5<<30 + 7
	m, err := unmarshal(TypeFileStart, marshal(&FileStart{ID: 2, Kind: FileDrop, Total: big, Count: 1}))
	if err != nil || m.(*FileStart).Total != big {
		t.Errorf("FileStart: %+v, %v", m, err)
	}
	m, err = unmarshal(TypeFileEntry, marshal(&FileEntry{ID: 2, Path: "a.bin", Size: big}))
	if err != nil || m.(*FileEntry).Size != big {
		t.Errorf("FileEntry: %+v, %v", m, err)
	}
	h, err := unmarshal(TypeHello, marshal(&Hello{MinVersion: 1, MaxVersion: 1, Capabilities: CapFiles | CapServerFiles}))
	if err != nil || !h.(*Hello).Capabilities.Has(CapServerFiles) || CapServerFiles != 1<<11 {
		t.Errorf("CapServerFiles: %+v, %v", h, err)
	}
}
