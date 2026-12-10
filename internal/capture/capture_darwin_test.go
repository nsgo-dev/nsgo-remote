package capture

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/macos"
)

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
