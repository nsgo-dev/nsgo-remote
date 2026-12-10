package encode

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/capture"
)

func nv12Frame(w, h int, yVal, uVal, vVal byte, release func()) *capture.Frame {
	y := make([]byte, w*h)
	for i := range y {
		y[i] = yVal
	}
	uv := make([]byte, w*(h/2))
	for i := 0; i < len(uv); i += 2 {
		uv[i], uv[i+1] = uVal, vVal
	}
	return capture.NewFrame(codec.Frame{
		Format:   codec.NV12,
		Width:    w,
		Height:   h,
		Data:     y,
		Stride:   w,
		UV:       uv,
		UVStride: w,
	}, time.Now(), release)
}

func TestEncodeAndDecodeNV12(t *testing.T) {
	encs, err := New()
	if err != nil {
		t.Skipf("no FFmpeg encoder available: %v", err)
	}
	codecs := encs.Codecs()
	if len(codecs) == 0 || codecs[0] != codec.H264 {
		t.Fatalf("Codecs() = %v, want %q first", codecs, codec.H264)
	}

	const w, h = 320, 180
	enc, err := encs.New(codec.H264, w, h)
	if err != nil {
		t.Fatalf("New encoder: %v", err)
	}
	defer enc.Close()

	dec, err := codec.NewDecoder(codec.DecoderConfig{Codec: codec.H264})
	if err != nil {
		t.Fatalf("NewDecoder: %v", err)
	}
	defer dec.Close()

	var released atomic.Int32
	onRelease := func() { released.Add(1) }

	// Encode initial keyframe and a couple of inter frames.
	for i := range 5 {
		f := nv12Frame(w, h, byte(40+i*30), 128, 128, onRelease)
		unit, key, err := enc.Encode(f, i == 0)
		if err != nil {
			t.Fatalf("frame %d: Encode: %v", i, err)
		}
		if len(unit) == 0 {
			t.Fatalf("frame %d: empty access unit", i)
		}
		if i == 0 && !key {
			t.Fatalf("frame 0: expected keyframe")
		}
		img, err := dec.Decode(unit)
		if err != nil {
			t.Fatalf("frame %d: Decode: %v", i, err)
		}
		if img != nil && (img.Bounds().Dx() != w || img.Bounds().Dy() != h) {
			t.Fatalf("frame %d: decoded %dx%d, want %dx%d", i, img.Bounds().Dx(), img.Bounds().Dy(), w, h)
		}
	}
	if got := released.Load(); got != 5 {
		t.Fatalf("frame release called %d times, want 5", got)
	}

	// Simulate dropped inter frames and recover with an on-demand keyframe.
	for i := range 3 {
		f := nv12Frame(w, h, byte(100+i*20), 100, 150, onRelease)
		if _, _, err := enc.Encode(f, false); err != nil {
			t.Fatalf("dropped frame %d: Encode: %v", i, err)
		}
	}
	dec.Flush()

	f := nv12Frame(w, h, 200, 128, 128, onRelease)
	unit, key, err := enc.Encode(f, true)
	if err != nil {
		t.Fatalf("recovery keyframe: Encode: %v", err)
	}
	if !key || len(unit) == 0 {
		t.Fatalf("recovery frame: key=%v len=%d, want non-empty keyframe", key, len(unit))
	}
	img, err := dec.Decode(unit)
	if err != nil {
		t.Fatalf("recovery keyframe: Decode: %v", err)
	}
	if img == nil {
		t.Fatalf("recovery keyframe: decoded nil image")
	}
	if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Fatalf("recovery keyframe: decoded %dx%d, want %dx%d", img.Bounds().Dx(), img.Bounds().Dy(), w, h)
	}
}

// Each backend the probe found opens and encodes, and New goes past one
// that fails to the next.
func TestBackends(t *testing.T) {
	encs, err := New()
	if err != nil {
		t.Skipf("no FFmpeg encoder available: %v", err)
	}
	names := encs.names[codec.H264]
	t.Logf("backends, best first: %v", names)
	const w, h = 1920, 1080
	for _, name := range append([]string{"no_such_encoder"}, names...) {
		one := &Encoders{codecs: encs.codecs, names: map[string][]string{codec.H264: {name}}}
		enc, err := one.New(codec.H264, w, h)
		if name == "no_such_encoder" {
			if err == nil {
				enc.Close()
				t.Fatal("a backend that does not exist opened")
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		// Some backends, as Media Foundation's, hold a frame or two back;
		// the asked keyframe still comes.
		var unit []byte
		var key bool
		for i := 0; i < 5 && len(unit) == 0 && err == nil; i++ {
			unit, key, err = enc.Encode(nv12Frame(w, h, 120, 128, 128, nil), i == 0)
		}
		enc.Close()
		if err != nil || len(unit) == 0 || !key {
			t.Errorf("%s: a keyframe of %d bytes, key %v, err %v", name, len(unit), key, err)
		}
	}
	fallback := &Encoders{codecs: encs.codecs, names: map[string][]string{codec.H264: append([]string{"no_such_encoder"}, names...)}}
	enc, err := fallback.New(codec.H264, w, h)
	if err != nil {
		t.Fatalf("New did not fall back past a failing backend: %v", err)
	}
	enc.Close()
}
