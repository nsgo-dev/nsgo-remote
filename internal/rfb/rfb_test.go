package rfb

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/aes"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// mockRFBServer simulates a macOS Screen Sharing (RFB 003.889) or standard RFB
// 3.8 server for testing security types, encodings, input events, and Bridge.
type mockRFBServer struct {
	banner     string // default "RFB 003.889\n"
	secTypes   []byte
	wantUser   string
	wantPass   string
	initW      int
	initH      int
	onReady    func(conn net.Conn, reqs <-chan fbuReq)
	keyEvents  chan keyEvent
	ptrEvents  chan ptrEvent
	accepts    atomic.Int32
	rejectOnce atomic.Bool
}

type fbuReq struct {
	inc        bool
	x, y, w, h uint16
}

type keyEvent struct {
	down bool
	sym  uint32
}

type ptrEvent struct {
	mask byte
	x, y uint16
}

func newMockRFBServer(t *testing.T, s *mockRFBServer) (string, func()) {
	t.Helper()
	if s.banner == "" {
		s.banner = "RFB 003.889\n"
	}
	if s.initW == 0 {
		s.initW, s.initH = 8, 8
	}
	if s.keyEvents == nil {
		s.keyEvents = make(chan keyEvent, 64)
	}
	if s.ptrEvents == nil {
		s.ptrEvents = make(chan ptrEvent, 64)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			s.accepts.Add(1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				s.serve(conn)
			}()
		}
	}()
	cleanup := func() {
		_ = l.Close()
		wg.Wait()
	}
	t.Cleanup(cleanup)
	return l.Addr().String(), cleanup
}

func (s *mockRFBServer) serve(conn net.Conn) {
	if _, err := conn.Write([]byte(s.banner)); err != nil {
		return
	}
	var cliBanner [12]byte
	if _, err := io.ReadFull(conn, cliBanner[:]); err != nil {
		return
	}
	if string(cliBanner[:]) != "RFB 003.008\n" {
		return
	}

	// Security types.
	secMsg := append([]byte{byte(len(s.secTypes))}, s.secTypes...)
	if _, err := conn.Write(secMsg); err != nil {
		return
	}
	var chosen [1]byte
	if _, err := io.ReadFull(conn, chosen[:]); err != nil {
		return
	}

	authOK := true
	switch chosen[0] {
	case SecNone:
		authOK = !s.rejectOnce.Swap(false)

	case SecVNCAuth:
		challenge := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
		if _, err := conn.Write(challenge[:]); err != nil {
			return
		}
		var resp [16]byte
		if _, err := io.ReadFull(conn, resp[:]); err != nil {
			return
		}
		want := vncDESResponse(challenge, s.wantPass)
		authOK = resp == want && !s.rejectOnce.Swap(false)

	case SecAppleDH:
		// 128-byte safe-ish prime (2^1024 - 105) for fast test DH.
		p := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 1024), big.NewInt(105))
		const keyLen = 128
		const gen uint16 = 2
		srvPriv := big.NewInt(0x123456789abcdef)
		srvPub := new(big.Int).Exp(big.NewInt(int64(gen)), srvPriv, p)

		hdr := make([]byte, 4+2*keyLen)
		binary.BigEndian.PutUint16(hdr[0:2], gen)
		binary.BigEndian.PutUint16(hdr[2:4], keyLen)
		p.FillBytes(hdr[4 : 4+keyLen])
		srvPub.FillBytes(hdr[4+keyLen : 4+2*keyLen])
		if _, err := conn.Write(hdr); err != nil {
			return
		}

		reply := make([]byte, 128+keyLen)
		if _, err := io.ReadFull(conn, reply); err != nil {
			return
		}
		cliPub := new(big.Int).SetBytes(reply[128:])
		shared := new(big.Int).Exp(cliPub, srvPriv, p)
		sharedBytes := make([]byte, keyLen)
		shared.FillBytes(sharedBytes)
		aesKey := md5.Sum(sharedBytes)
		block, _ := aes.NewCipher(aesKey[:])
		plain := make([]byte, 128)
		for off := 0; off < 128; off += aes.BlockSize {
			block.Decrypt(plain[off:off+aes.BlockSize], reply[off:off+aes.BlockSize])
		}
		gotUser := cstr(plain[0:64])
		gotPass := cstr(plain[64:128])
		authOK = gotUser == s.wantUser && gotPass == s.wantPass && !s.rejectOnce.Swap(false)

	default:
		return
	}

	if !authOK {
		reason := "bad credentials"
		var fail bytes.Buffer
		_ = binary.Write(&fail, binary.BigEndian, uint32(1))
		_ = binary.Write(&fail, binary.BigEndian, uint32(len(reason)))
		fail.WriteString(reason)
		_, _ = conn.Write(fail.Bytes())
		return
	}
	_ = binary.Write(conn, binary.BigEndian, uint32(0))

	// ClientInit.
	var shared [1]byte
	if _, err := io.ReadFull(conn, shared[:]); err != nil {
		return
	}

	// ServerInit.
	var initBuf bytes.Buffer
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(s.initW))
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(s.initH))
	initBuf.Write(make([]byte, 16)) // server pixel format
	name := "macOS Lock Screen"
	_ = binary.Write(&initBuf, binary.BigEndian, uint32(len(name)))
	initBuf.WriteString(name)
	if _, err := conn.Write(initBuf.Bytes()); err != nil {
		return
	}

	reqs := make(chan fbuReq, 16)
	if s.onReady != nil {
		go s.onReady(conn, reqs)
	}

	// Read client messages.
	for {
		var t [1]byte
		if _, err := io.ReadFull(conn, t[:]); err != nil {
			close(reqs)
			return
		}
		switch t[0] {
		case clientSetPixelFormat:
			var rest [19]byte
			if _, err := io.ReadFull(conn, rest[:]); err != nil {
				close(reqs)
				return
			}
		case clientSetEncodings:
			var hdr [3]byte
			if _, err := io.ReadFull(conn, hdr[:]); err != nil {
				close(reqs)
				return
			}
			n := int(binary.BigEndian.Uint16(hdr[1:3]))
			if _, err := io.CopyN(io.Discard, conn, int64(n)*4); err != nil {
				close(reqs)
				return
			}
		case clientFramebufferReq:
			var rest [9]byte
			if _, err := io.ReadFull(conn, rest[:]); err != nil {
				close(reqs)
				return
			}
			reqs <- fbuReq{
				inc: rest[0] != 0,
				x:   binary.BigEndian.Uint16(rest[1:3]),
				y:   binary.BigEndian.Uint16(rest[3:5]),
				w:   binary.BigEndian.Uint16(rest[5:7]),
				h:   binary.BigEndian.Uint16(rest[7:9]),
			}
		case clientKeyEvent:
			var rest [7]byte
			if _, err := io.ReadFull(conn, rest[:]); err != nil {
				close(reqs)
				return
			}
			s.keyEvents <- keyEvent{down: rest[0] != 0, sym: binary.BigEndian.Uint32(rest[3:7])}
		case clientPointerEvent:
			var rest [5]byte
			if _, err := io.ReadFull(conn, rest[:]); err != nil {
				close(reqs)
				return
			}
			s.ptrEvents <- ptrEvent{
				mask: rest[0],
				x:    binary.BigEndian.Uint16(rest[1:3]),
				y:    binary.BigEndian.Uint16(rest[3:5]),
			}
		default:
			close(reqs)
			return
		}
	}
}

func cstr(b []byte) string {
	for i, v := range b {
		if v == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func writeFBU(w io.Writer, rects ...[]byte) error {
	var buf bytes.Buffer
	buf.WriteByte(msgFramebufferUpdate)
	buf.WriteByte(0)
	_ = binary.Write(&buf, binary.BigEndian, uint16(len(rects)))
	for _, r := range rects {
		buf.Write(r)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func rectHeader(x, y, w, h uint16, enc int32) []byte {
	var b [12]byte
	binary.BigEndian.PutUint16(b[0:2], x)
	binary.BigEndian.PutUint16(b[2:4], y)
	binary.BigEndian.PutUint16(b[4:6], w)
	binary.BigEndian.PutUint16(b[6:8], h)
	binary.BigEndian.PutUint32(b[8:12], uint32(enc))
	return b[:]
}

func TestSecurityTypes(t *testing.T) {
	t.Run("Type1_None", func(t *testing.T) {
		addr, _ := newMockRFBServer(t, &mockRFBServer{
			secTypes: []byte{SecNone},
		})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		c, err := Dial(ctx, addr, nil)
		if err != nil {
			t.Fatalf("Dial(SecNone): %v", err)
		}
		_ = c.Close()
	})

	t.Run("Type2_VNCAuth_success_and_failure", func(t *testing.T) {
		addr, _ := newMockRFBServer(t, &mockRFBServer{
			secTypes: []byte{SecVNCAuth},
			wantPass: "pass1234",
		})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		// Wrong password fails with ErrAuthFailed.
		if _, err := Dial(ctx, addr, func(_ context.Context, ch AuthChallenge) (string, string, error) {
			if ch.NeedUsername {
				t.Error("VNCAuth set NeedUsername=true, want false")
			}
			return "", "wrongpw", nil
		}); !errors.Is(err, ErrAuthFailed) {
			t.Fatalf("wrong VNCAuth err = %v, want ErrAuthFailed", err)
		}

		// Correct password succeeds.
		c, err := Dial(ctx, addr, func(_ context.Context, ch AuthChallenge) (string, string, error) {
			return "", "pass1234", nil
		})
		if err != nil {
			t.Fatalf("Dial(SecVNCAuth): %v", err)
		}
		_ = c.Close()
	})

	t.Run("Type30_AppleDH_success_and_failure", func(t *testing.T) {
		addr, _ := newMockRFBServer(t, &mockRFBServer{
			secTypes: []byte{35, SecAppleDH, SecVNCAuth},
			wantUser: "oneo",
			wantPass: "My$ecretP@ss!",
		})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		// Wrong credentials fail with ErrAuthFailed.
		if _, err := Dial(ctx, addr, func(_ context.Context, ch AuthChallenge) (string, string, error) {
			if !ch.NeedUsername {
				t.Error("AppleDH set NeedUsername=false, want true")
			}
			return "oneo", "nope", nil
		}); !errors.Is(err, ErrAuthFailed) {
			t.Fatalf("wrong AppleDH err = %v, want ErrAuthFailed", err)
		}

		// Correct credentials succeed.
		c, err := Dial(ctx, addr, func(_ context.Context, ch AuthChallenge) (string, string, error) {
			return "oneo", "My$ecretP@ss!", nil
		})
		if err != nil {
			t.Fatalf("Dial(SecAppleDH): %v", err)
		}
		_ = c.Close()
	})
}

func TestEncodingsAndInput(t *testing.T) {
	var (
		zlibBuf bytes.Buffer
		zrleBuf bytes.Buffer
	)
	zw := zlib.NewWriter(&zlibBuf)
	zrw := zlib.NewWriter(&zrleBuf)
	zlibChunk := func(raw []byte) []byte {
		zlibBuf.Reset()
		_, _ = zw.Write(raw)
		_ = zw.Flush()
		out := append([]byte(nil), zlibBuf.Bytes()...)
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(len(out)))
		return append(hdr[:], out...)
	}
	zrleChunk := func(raw []byte) []byte {
		zrleBuf.Reset()
		_, _ = zrw.Write(raw)
		_ = zrw.Flush()
		out := append([]byte(nil), zrleBuf.Bytes()...)
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(len(out)))
		return append(hdr[:], out...)
	}

	srv := &mockRFBServer{
		secTypes: []byte{SecNone},
		initW:    4,
		initH:    4,
		onReady: func(conn net.Conn, reqs <-chan fbuReq) {
			// Wait for initial FramebufferUpdateRequest.
			if _, ok := <-reqs; !ok {
				return
			}
			// 1. Raw 2x2 at (0,0) + CopyRect to (2,0) + Cursor (2x2, hot 1,0).
			rawPix := []byte{
				10, 20, 30, 255, 40, 50, 60, 255,
				70, 80, 90, 255, 100, 110, 120, 255,
			}
			rRaw := append(rectHeader(0, 0, 2, 2, EncodingRaw), rawPix...)
			var copyPos [4]byte
			binary.BigEndian.PutUint16(copyPos[0:2], 0)
			binary.BigEndian.PutUint16(copyPos[2:4], 0)
			rCopy := append(rectHeader(2, 0, 2, 2, EncodingCopyRect), copyPos[:]...)

			// Cursor: 2x2 BGRA + 1-byte-per-row bitmask (0xC0 = both pixels opaque, 0x80 = left opaque only).
			curPix := []byte{
				1, 2, 3, 0, 4, 5, 6, 0,
				7, 8, 9, 0, 10, 11, 12, 0,
			}
			curMask := []byte{0xC0, 0x80}
			rCur := append(rectHeader(1, 0, 2, 2, EncodingCursor), curPix...)
			rCur = append(rCur, curMask...)
			_ = writeFBU(conn, rRaw, rCopy, rCur)

			// 2. Zlib (two sequential rectangles on the SAME persistent zlib stream).
			if _, ok := <-reqs; !ok {
				return
			}
			z1 := []byte{11, 22, 33, 255, 44, 55, 66, 255}
			rZ1 := append(rectHeader(0, 2, 2, 1, EncodingZlib), zlibChunk(z1)...)
			z2 := []byte{77, 88, 99, 255, 12, 34, 56, 255}
			rZ2 := append(rectHeader(2, 2, 2, 1, EncodingZlib), zlibChunk(z2)...)
			_ = writeFBU(conn, rZ1, rZ2)

			// 3. ZRLE covering Solid (1), Raw (0), Packed Palette 1-bit (2), Plain RLE (128), Palette RLE (130).
			if _, ok := <-reqs; !ok {
				return
			}
			// 3a: Solid 2x1 at (0,3): sub=1, CPixel=[9,8,7]
			rZRLE1 := append(rectHeader(0, 3, 2, 1, EncodingZRLE), zrleChunk([]byte{1, 9, 8, 7})...)
			// 3b: Packed palette (2 colors) 2x1 at (2,3): sub=2, pal0=[1,2,3], pal1=[4,5,6], row=0b0100_0000 (0x40)
			rZRLE2 := append(rectHeader(2, 3, 2, 1, EncodingZRLE), zrleChunk([]byte{2, 1, 2, 3, 4, 5, 6, 0x40})...)
			// 3c: Plain RLE 2x1 at (0,0): sub=128, CPixel=[5,6,7], run=2 -> byte 1 (1+1=2)
			rZRLE3 := append(rectHeader(0, 0, 2, 1, EncodingZRLE), zrleChunk([]byte{128, 5, 6, 7, 1})...)
			// 3d: Palette RLE (2 colors) 2x1 at (2,0): sub=130, pal0=[8,9,10], pal1=[11,12,13], run of pal1 len=2 (0x81, 1)
			rZRLE4 := append(rectHeader(2, 0, 2, 1, EncodingZRLE), zrleChunk([]byte{130, 8, 9, 10, 11, 12, 13, 0x81, 1})...)
			_ = writeFBU(conn, rZRLE1, rZRLE2, rZRLE3, rZRLE4)

			// 4. DesktopSize resize to 6x4 followed by Raw fill.
			if _, ok := <-reqs; !ok {
				return
			}
			_ = writeFBU(conn, rectHeader(0, 0, 6, 4, EncodingDesktopSize))
			// Expect non-incremental request for 6x4.
			req, ok := <-reqs
			if !ok || req.inc || req.w != 6 || req.h != 4 {
				return
			}
			fill := bytes.Repeat([]byte{1, 2, 3, 255}, 6*4)
			_ = writeFBU(conn, append(rectHeader(0, 0, 6, 4, EncodingRaw), fill...))
		},
	}

	addr, _ := newMockRFBServer(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c, err := Dial(ctx, addr, nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	// Check Frame 1 (Raw + CopyRect).
	f1, err := c.NextFrame(ctx)
	if err != nil {
		t.Fatalf("NextFrame 1: %v", err)
	}
	if f1.Width != 4 || f1.Height != 4 {
		t.Fatalf("f1 size = %dx%d, want 4x4", f1.Width, f1.Height)
	}
	// Pixel (0,0) = [10,20,30,255], CopyRect copied it to (2,0).
	if got := f1.Data[2*4 : 3*4]; !bytes.Equal(got, []byte{10, 20, 30, 255}) {
		t.Errorf("CopyRect pixel (2,0) = %v, want [10 20 30 255]", got)
	}

	// Check Cursor pseudo-encoding (BGRA + mask -> straight RGBA).
	cur, ok, err := c.NextCursor(ctx, nil)
	if err != nil || !ok || cur.Shape == nil {
		t.Fatalf("NextCursor = (%+v, %v, %v)", cur, ok, err)
	}
	wantCurRGBA := []byte{
		3, 2, 1, 255, 6, 5, 4, 255,
		9, 8, 7, 255, 0, 0, 0, 0,
	}
	if cur.Shape.HotX != 1 || cur.Shape.HotY != 0 || !bytes.Equal(cur.Shape.Pixels, wantCurRGBA) {
		t.Errorf("cursor shape = %+v, want hot=(1,0) rgba=%v", cur.Shape, wantCurRGBA)
	}

	// Check Frame 2 (persistent Zlib).
	f2, err := c.NextFrame(ctx)
	if err != nil {
		t.Fatalf("NextFrame 2: %v", err)
	}
	row2 := f2.Data[2*f2.Stride : 3*f2.Stride]
	wantRow2 := []byte{11, 22, 33, 255, 44, 55, 66, 255, 77, 88, 99, 255, 12, 34, 56, 255}
	if !bytes.Equal(row2, wantRow2) {
		t.Errorf("Zlib row 2 = %v, want %v", row2, wantRow2)
	}

	// Check Frame 3 (persistent ZRLE: Solid, Packed Palette, Plain RLE, Palette RLE).
	f3, err := c.NextFrame(ctx)
	if err != nil {
		t.Fatalf("NextFrame 3: %v", err)
	}
	row3 := f3.Data[3*f3.Stride : 4*f3.Stride]
	wantRow3 := []byte{9, 8, 7, 255, 9, 8, 7, 255, 1, 2, 3, 255, 4, 5, 6, 255}
	if !bytes.Equal(row3, wantRow3) {
		t.Errorf("ZRLE row 3 = %v, want %v", row3, wantRow3)
	}
	row0 := f3.Data[0:f3.Stride]
	wantRow0 := []byte{5, 6, 7, 255, 5, 6, 7, 255, 11, 12, 13, 255, 11, 12, 13, 255}
	if !bytes.Equal(row0, wantRow0) {
		t.Errorf("ZRLE row 0 = %v, want %v", row0, wantRow0)
	}

	// Check Frame 4/5 (DesktopSize 6x4).
	for {
		f, err := c.NextFrame(ctx)
		if err != nil {
			t.Fatalf("NextFrame resize: %v", err)
		}
		if f.Width == 6 && f.Height == 4 && bytes.Equal(f.Data[0:4], []byte{1, 2, 3, 255}) {
			break
		}
	}

	// Verify Key (Shift+A -> 'A', Return), Text (Unicode), Pointer (button bit order), and Wheel.
	c.Key(hidLeftShift, true)
	c.Key(0x04, true) // KeyA -> 'A'
	c.Key(0x04, false)
	c.Key(hidLeftShift, false)
	c.Text("中")
	c.Pointer(3, 2, server.ButtonLeft|server.ButtonRight)
	c.Wheel(120, 120)

	wantKeys := []keyEvent{
		{true, xkShiftL},
		{true, 'A'},
		{false, 'A'},
		{false, xkShiftL},
		{true, xkUnicodeBase | '中'},
		{false, xkUnicodeBase | '中'},
	}
	for _, want := range wantKeys {
		select {
		case got := <-srv.keyEvents:
			if got != want {
				t.Errorf("keyEvent = %+v, want %+v", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for keyEvent %+v", want)
		}
	}

	wantPtrs := []ptrEvent{
		{0x01 | 0x04, 3, 2},        // left + right
		{0x01 | 0x04 | 0x08, 3, 2}, // wheel up press
		{0x01 | 0x04, 3, 2},        // wheel up release
		{0x01 | 0x04 | 0x40, 3, 2}, // wheel right press
		{0x01 | 0x04, 3, 2},        // wheel right release
	}
	for _, want := range wantPtrs {
		select {
		case got := <-srv.ptrEvents:
			if got != want {
				t.Errorf("ptrEvent = %+v, want %+v", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for ptrEvent %+v", want)
		}
	}
}

func TestBridgeLifecycle(t *testing.T) {
	t.Run("unreachable_returns_screen_sharing_error", func(t *testing.T) {
		b := NewBridge(BridgeConfig{
			Address:  "127.0.0.1:1",
			IsLocked: func() bool { return true },
			Dial: func(context.Context, string) (net.Conn, error) {
				return nil, errors.New("connection refused")
			},
		})
		_, err := b.EnsureConnected(context.Background())
		if !errors.Is(err, server.ErrScreenSharingUnavailable) {
			t.Fatalf("err = %v, want server.ErrScreenSharingUnavailable", err)
		}
	})

	t.Run("retries_auth_and_wipes_credentials_on_deactivate", func(t *testing.T) {
		addr, _ := newMockRFBServer(t, &mockRFBServer{
			secTypes: []byte{SecAppleDH},
			wantUser: "alice",
			wantPass: "goodpw",
		})
		var locked atomic.Bool
		locked.Store(true)
		b := NewBridge(BridgeConfig{
			Address:      addr,
			IsLocked:     locked.Load,
			PollInterval: 10 * time.Millisecond,
		})
		var prompts []server.AuthRequest
		b.SetAuthRequester(func(_ context.Context, req server.AuthRequest) (string, string, error) {
			prompts = append(prompts, req)
			if len(prompts) == 1 {
				return "alice", "badpw", nil
			}
			return "alice", "goodpw", nil
		})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cli, err := b.EnsureConnected(ctx)
		if err != nil {
			t.Fatalf("EnsureConnected: %v", err)
		}
		if cli == nil || b.Client() != cli {
			t.Fatal("Bridge did not expose active client")
		}
		if len(prompts) != 2 || !prompts[0].NeedUsername || prompts[0].Message != "" || prompts[1].Message == "" {
			t.Errorf("prompts = %+v, want initial empty message then retry error message", prompts)
		}

		// Deactivate (unlock / session end) closes client and clears credentials.
		b.Deactivate()
		if b.Client() != nil {
			t.Error("Client() still non-nil after Deactivate")
		}
		b.mu.Lock()
		hasCred, u, p := b.hasCred, b.credUser, b.credPass
		b.mu.Unlock()
		if hasCred || u != "" || p != "" {
			t.Errorf("credentials not cleared on Deactivate: hasCred=%v u=%q p=%q", hasCred, u, p)
		}
	})

	t.Run("canceled_auth_returns_ErrAuthCanceled", func(t *testing.T) {
		addr, _ := newMockRFBServer(t, &mockRFBServer{
			secTypes: []byte{SecAppleDH},
			wantUser: "alice",
			wantPass: "goodpw",
		})
		b := NewBridge(BridgeConfig{
			Address:      addr,
			IsLocked:     func() bool { return true },
			PollInterval: 10 * time.Millisecond,
		})
		b.SetAuthRequester(func(context.Context, server.AuthRequest) (string, string, error) {
			return "", "", nil
		})
		_, err := b.EnsureConnected(context.Background())
		if !errors.Is(err, ErrAuthCanceled) {
			t.Fatalf("err = %v, want ErrAuthCanceled", err)
		}
	})

	t.Run("local_unlock_cancels_pending_auth", func(t *testing.T) {
		addr, _ := newMockRFBServer(t, &mockRFBServer{
			secTypes: []byte{SecAppleDH},
			wantUser: "alice",
			wantPass: "goodpw",
		})
		var locked atomic.Bool
		locked.Store(true)
		b := NewBridge(BridgeConfig{
			Address:      addr,
			IsLocked:     locked.Load,
			PollInterval: 10 * time.Millisecond,
		})
		inAuth := make(chan struct{})
		b.SetAuthRequester(func(ctx context.Context, _ server.AuthRequest) (string, string, error) {
			close(inAuth)
			<-ctx.Done()
			return "", "", ctx.Err()
		})

		go func() {
			<-inAuth
			locked.Store(false)
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, err := b.EnsureConnected(ctx); !errors.Is(err, ErrUnlocked) {
			t.Fatalf("err = %v, want ErrUnlocked", err)
		}
	})
}
