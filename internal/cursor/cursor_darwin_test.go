package cursor

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/macos"
	"github.com/nsgo-dev/nsgo-remote/internal/rfb"
	"github.com/nsgo-dev/nsgo-remote/server"
)

func TestPremulBGRAToStraightRGBA(t *testing.T) {
	// 2x2 cursor with 4 bytes of row padding (rowBytes = 12).
	src := []byte{
		// row 0: transparent, opaque blue (BGRA: 255,0,0,255)
		0, 0, 0, 0, 255, 0, 0, 255, 99, 99, 99, 99,
		// row 1: 50% red (premul BGRA: 0,0,128,128), opaque green (BGRA: 0,255,0,255)
		0, 0, 128, 128, 0, 255, 0, 255, 88, 88, 88, 88,
	}
	got := premulBGRAToStraightRGBA(src, 2, 2, 12)
	want := []byte{
		0, 0, 0, 0, 0, 0, 255, 255,
		255, 0, 0, 128, 0, 255, 0, 255,
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("premulBGRAToStraightRGBA = %v, want %v", got, want)
	}
}

func TestPointToPixel(t *testing.T) {
	bounds := macos.Rect{Origin: macos.Point{X: 0, Y: 0}}
	bounds.Size.Width = 1512
	bounds.Size.Height = 982

	x, y, inside := pointToPixel(macos.Point{X: 756, Y: 491}, bounds, 3024, 1964)
	if !inside || x != 1512 || y != 982 {
		t.Fatalf("center = (%d,%d,%v), want (1512,982,true)", x, y, inside)
	}

	x, y, inside = pointToPixel(macos.Point{X: -10, Y: 2000}, bounds, 3024, 1964)
	if inside || x != 0 || y != 1963 {
		t.Fatalf("outside = (%d,%d,%v), want (0,1963,false)", x, y, inside)
	}
}

func TestMacOSCursor(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_MACOS") == "" {
		t.Skip("set NSGO_REMOTE_MACOS=1 to read the real macOS cursor")
	}
	cur, err := New()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	st, err := cur.Next(ctx)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if st.Shape == nil || st.Shape.Width <= 0 || st.Shape.Height <= 0 {
		t.Fatalf("initial cursor has no shape: %+v", st)
	}
	if want := st.Shape.Width * st.Shape.Height * 4; len(st.Shape.Pixels) != want {
		t.Fatalf("shape pixels = %d bytes, want %d", len(st.Shape.Pixels), want)
	}
	t.Logf("cursor at (%d,%d) visible=%v shape=%dx%d hot=(%d,%d)",
		st.X, st.Y, st.Visible, st.Shape.Width, st.Shape.Height, st.Shape.HotX, st.Shape.HotY)
}

func TestMacCursorForwardsRFBCursorAndResumesNative(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("RFB 003.889\n"))
		_, _ = io.CopyN(io.Discard, conn, 12)
		_, _ = conn.Write([]byte{1, rfb.SecNone})
		_, _ = io.CopyN(io.Discard, conn, 1)
		_ = binary.Write(conn, binary.BigEndian, uint32(0))
		_, _ = io.CopyN(io.Discard, conn, 1)
		var init bytes.Buffer
		_ = binary.Write(&init, binary.BigEndian, uint16(800))
		_ = binary.Write(&init, binary.BigEndian, uint16(600))
		init.Write(make([]byte, 20))
		_, _ = conn.Write(init.Bytes())
		for {
			var b [1]byte
			if _, err := io.ReadFull(conn, b[:]); err != nil {
				return
			}
			switch b[0] {
			case 0:
				_, _ = io.CopyN(io.Discard, conn, 19)
			case 2:
				var h [3]byte
				_, _ = io.ReadFull(conn, h[:])
				_, _ = io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint16(h[1:3]))*4)
			case 3:
				_, _ = io.CopyN(io.Discard, conn, 9)
				// Send a 1x1 opaque red cursor via EncodingCursor.
				var msg bytes.Buffer
				msg.Write([]byte{0, 0, 0, 1})
				_ = binary.Write(&msg, binary.BigEndian, uint16(0))
				_ = binary.Write(&msg, binary.BigEndian, uint16(0))
				_ = binary.Write(&msg, binary.BigEndian, uint16(1))
				_ = binary.Write(&msg, binary.BigEndian, uint16(1))
				_ = binary.Write(&msg, binary.BigEndian, int32(rfb.EncodingCursor))
				msg.Write([]byte{0, 0, 255, 0}) // BGRA red
				msg.WriteByte(0x80)             // opaque mask
				_, _ = conn.Write(msg.Bytes())
			}
		}
	}()

	var locked atomic.Bool
	locked.Store(true)
	bridge := rfb.NewBridge(rfb.BridgeConfig{Address: l.Addr().String(), IsLocked: locked.Load})
	defer bridge.Deactivate()
	if _, err := bridge.EnsureConnected(context.Background()); err != nil {
		t.Fatalf("EnsureConnected: %v", err)
	}

	nativeCount := 0
	cur := &macCursor{
		bridge: bridge,
		sampleFn: func() (server.CursorState, bool) {
			nativeCount++
			return server.CursorState{X: 42, Y: 84, Visible: true}, true
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Locked: receives RFB cursor shape.
	st, err := cur.Next(ctx)
	if err != nil {
		t.Fatalf("locked Next: %v", err)
	}
	if st.Shape == nil || !bytes.Equal(st.Shape.Pixels, []byte{255, 0, 0, 255}) {
		t.Fatalf("RFB cursor = %+v, want 1x1 opaque red RGBA", st)
	}

	// Unlock: deactivating bridge wakes cursor and resumes native sampling.
	locked.Store(false)
	bridge.Deactivate()
	st2, err := cur.Next(ctx)
	if err != nil {
		t.Fatalf("unlocked Next: %v", err)
	}
	if st2.X != 42 || st2.Y != 84 || !st2.Visible || nativeCount == 0 {
		t.Fatalf("resumed native cursor = %+v (nativeCount=%d), want (42,84,true)", st2, nativeCount)
	}
}
