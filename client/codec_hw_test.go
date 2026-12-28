package client

import (
	_ "embed"
	"runtime"
	"slices"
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

// TestMediaDecoderPlanesAreTheirOwn checks decoding a picture leaves the
// planes of the one before alone, which the GPU may still read.
func TestMediaDecoderPlanesAreTheirOwn(t *testing.T) {
	if _, err := codec.Decoders(); err != nil {
		t.Skipf("FFmpeg codec libraries unavailable: %v", err)
	}
	dec, err := MediaDecoders().New(codec.H264, 64, 48)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	var last *codec.Frame
	for range 3 {
		f, err := dec.(nv12Decoder).DecodeNV12(keyframe)
		if err != nil || f == nil {
			t.Fatalf("decoded %v, %v", f, err)
		}
		if last != nil {
			for _, b := range slices.Concat(last.Data, last.UV) {
				if b != 0xa5 {
					t.Fatal("decoding wrote into the planes of an earlier picture")
				}
			}
		}
		for _, plane := range [][]byte{f.Data, f.UV} {
			for i := range plane {
				plane[i] = 0xa5
			}
		}
		last = f
	}
}
