package capture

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

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/macos"
	"github.com/oneo-me/nsgo-remote/internal/rfb"
	"github.com/oneo-me/nsgo-remote/server"
)

func startStubRFB(t *testing.T, w, h int, pixel [4]byte) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = conn.Write([]byte("RFB 003.889\n"))
				var b [12]byte
				if _, err := io.ReadFull(conn, b[:]); err != nil {
					return
				}
				_, _ = conn.Write([]byte{1, rfb.SecNone})
				var sec [1]byte
				if _, err := io.ReadFull(conn, sec[:]); err != nil {
					return
				}
				_ = binary.Write(conn, binary.BigEndian, uint32(0))
				var ci [1]byte
				if _, err := io.ReadFull(conn, ci[:]); err != nil {
					return
				}
				var init bytes.Buffer
				_ = binary.Write(&init, binary.BigEndian, uint16(w))
				_ = binary.Write(&init, binary.BigEndian, uint16(h))
				init.Write(make([]byte, 16))
				_ = binary.Write(&init, binary.BigEndian, uint32(0))
				_, _ = conn.Write(init.Bytes())

				frame := bytes.Repeat(pixel[:], w*h)
				for {
					var t1 [1]byte
					if _, err := io.ReadFull(conn, t1[:]); err != nil {
						return
					}
					switch t1[0] {
					case 0: // SetPixelFormat
						_, _ = io.CopyN(io.Discard, conn, 19)
					case 2: // SetEncodings
						var h3 [3]byte
						_, _ = io.ReadFull(conn, h3[:])
						n := int(binary.BigEndian.Uint16(h3[1:3]))
						_, _ = io.CopyN(io.Discard, conn, int64(n)*4)
					case 3: // FramebufferUpdateRequest
						_, _ = io.CopyN(io.Discard, conn, 9)
						var msg bytes.Buffer
						msg.Write([]byte{0, 0, 0, 1}) // FBU, 1 rect
						_ = binary.Write(&msg, binary.BigEndian, uint16(0))
						_ = binary.Write(&msg, binary.BigEndian, uint16(0))
						_ = binary.Write(&msg, binary.BigEndian, uint16(w))
						_ = binary.Write(&msg, binary.BigEndian, uint16(h))
						_ = binary.Write(&msg, binary.BigEndian, uint32(rfb.EncodingRaw))
						msg.Write(frame)
						_, _ = conn.Write(msg.Bytes())
					case 4:
						_, _ = io.CopyN(io.Discard, conn, 7)
					case 5:
						_, _ = io.CopyN(io.Discard, conn, 5)
					default:
						return
					}
				}
			}(c)
		}
	}()
	return l.Addr().String()
}

func TestMacOSLockUnlockBridgeSwitch(t *testing.T) {
	addr := startStubRFB(t, 8, 6, [4]byte{10, 20, 30, 255})
	var locked atomic.Bool
	bridge := rfb.NewBridge(rfb.BridgeConfig{
		Address:      addr,
		IsLocked:     locked.Load,
		PollInterval: 10 * time.Millisecond,
	})
	var nativeStops atomic.Int32
	cap := &macCapturer{
		ready:    make(chan struct{}, 1),
		bridge:   bridge,
		lockPoll: 10 * time.Millisecond,
		nativeNextFn: func(ctx context.Context) (*Frame, error) {
			return NewFrame(codec.Frame{
				Format: codec.NV12, Width: 16, Height: 12,
				Data: make([]byte, 16*12), Stride: 16,
				UV: make([]byte, 16*6), UVStride: 16,
			}, time.Now(), nil), nil
		},
		nativeStopFn: func() { nativeStops.Add(1) },
	}
	var _ server.AuthAware = cap

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Unlocked -> native NV12 frame.
	f1, err := cap.Next(ctx)
	if err != nil {
		t.Fatalf("unlocked Next: %v", err)
	}
	if cf := f1.(*Frame); cf.Format != codec.NV12 {
		t.Fatalf("unlocked format = %v, want NV12", cf.Format)
	}

	// 2. Lock -> stops native capture, connects loopback RFB, yields BGRA frame.
	locked.Store(true)
	f2, err := cap.Next(ctx)
	if err != nil {
		t.Fatalf("locked Next: %v", err)
	}
	cf2 := f2.(*Frame)
	if cf2.Format != codec.BGRA || cf2.Width != 8 || cf2.Height != 6 {
		t.Fatalf("locked frame = %dx%d %v, want 8x6 BGRA", cf2.Width, cf2.Height, cf2.Format)
	}
	if nativeStops.Load() < 1 {
		t.Error("native capture was not stopped when switching to locked RFB")
	}
	if bridge.Client() == nil {
		t.Error("expected active RFB client on bridge while locked")
	}

	// 3. Unlock -> tears down RFB and resumes native NV12 seamlessly.
	locked.Store(false)
	f3, err := cap.Next(ctx)
	if err != nil {
		t.Fatalf("re-unlocked Next: %v", err)
	}
	if cf3 := f3.(*Frame); cf3.Format != codec.NV12 {
		t.Fatalf("re-unlocked format = %v, want NV12", cf3.Format)
	}
	if bridge.Client() != nil {
		t.Error("expected bridge RFB client closed after unlock")
	}

	cancel()
	_, _ = cap.Next(ctx)
}

func TestMacOSCapture(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_MACOS") == "" {
		t.Skip("set NSGO_REMOTE_MACOS=1 to capture the real macOS display")
	}
	cap, err := New()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	f, err := cap.Next(ctx)
	if err != nil {
		cancel()
		t.Fatalf("Next: %v", err)
	}
	cf, ok := f.(*Frame)
	if !ok {
		cancel()
		t.Fatalf("frame type %T, want *capture.Frame", f)
	}
	w, h := cf.Size()
	wantW, wantH := evenPixelSize(macos.CGMainDisplayID())
	if w != wantW || h != wantH {
		cf.Done()
		cancel()
		t.Fatalf("captured %dx%d, want %dx%d", w, h, wantW, wantH)
	}
	if cf.Format != codec.NV12 {
		cf.Done()
		cancel()
		t.Fatalf("captured format %v, want NV12", cf.Format)
	}
	t.Logf("captured %dx%d %v (yStride=%d uvStride=%d)", w, h, cf.Format, cf.Stride, cf.UVStride)
	cf.Done()
	cancel()

	// Drain cancellation so ScreenCaptureKit stops cleanly, then verify a
	// second session can start again on the same Capturer.
	if _, err := cap.Next(ctx); err == nil {
		t.Fatal("expected context error after cancel")
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	f2, err := cap.Next(ctx2)
	if err != nil {
		t.Fatalf("second session Next: %v", err)
	}
	f2.(*Frame).Done()
	cancel2()
	_, _ = cap.Next(ctx2)
}
