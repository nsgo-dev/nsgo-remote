package client

import (
	_ "embed"
	"runtime"
	"testing"

	"github.com/nsgo-dev/nsgo-media/codec"
)

// keyframe is a 64x48 H.264 keyframe VideoToolbox encoded, as the iOS
// simulator cannot.
//
//go:embed testdata/keyframe.h264
var keyframe []byte

// TestMediaDecoderHardware decodes a keyframe through NSGo Media on
// VideoToolbox on macOS and iOS, its simulator included.
func TestMediaDecoderHardware(t *testing.T) {
	if _, err := codec.Decoders(); err != nil {
		t.Skipf("FFmpeg codec libraries unavailable: %v", err)
	}
	dec, err := MediaDecoders().New(codec.H264, 64, 48)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	img, err := dec.Decode(keyframe)
	if err != nil {
		t.Fatal(err)
	}
	if img == nil || img.Bounds().Dx() != 64 || img.Bounds().Dy() != 48 {
		t.Fatalf("decoded %v, want a 64x48 picture", img)
	}
	hw := dec.(*codecDecoder).dec.Hardware()
	t.Logf("decoded on hardware: %v", hw)
	if (runtime.GOOS == "darwin" || runtime.GOOS == "ios") && !hw {
		t.Fatal("decoding fell back to software")
	}
}
