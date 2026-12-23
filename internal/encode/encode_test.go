package encode

import (
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/server"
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

// eachCodec runs test on each codec this machine encodes.
func eachCodec(t *testing.T, test func(t *testing.T, encs *Encoders, name string)) {
	encs, err := New()
	if err != nil {
		t.Skipf("no FFmpeg encoder available: %v", err)
	}
	if !slices.Contains(encs.Codecs(), codec.H264) {
		t.Errorf("Codecs() = %v, without %s", encs.Codecs(), codec.H264)
	}
	for _, name := range encs.Codecs() {
		t.Run(name, func(t *testing.T) { test(t, encs, name) })
	}
}

func TestEncodeAndDecodeNV12(t *testing.T) { eachCodec(t, encodeAndDecode) }

func encodeAndDecode(t *testing.T, encs *Encoders, name string) {
	if caps, _ := codec.Decoders(); !slices.ContainsFunc(caps, func(c codec.Capability) bool { return c.Codec == name }) {
		t.Skipf("no %s decoder", name)
	}
	const w, h = 320, 180
	enc, err := encs.New(name, w, h)
	if err != nil {
		t.Fatalf("New encoder: %v", err)
	}
	defer enc.Close()

	dec, err := codec.NewDecoder(codec.DecoderConfig{Codec: name})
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
	if runtime.GOOS == "darwin" && !dec.Hardware() {
		t.Error("decoding fell back to software")
	}
	if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Fatalf("recovery keyframe: decoded %dx%d, want %dx%d", img.Bounds().Dx(), img.Bounds().Dy(), w, h)
	}
}

// Each backend the probe found opens and encodes, and New goes past one
// that fails to the next.
func TestBackends(t *testing.T) { eachCodec(t, backends) }

func backends(t *testing.T, encs *Encoders, codecName string) {
	names := encs.names[codecName]
	t.Logf("backends, best first: %v", names)
	const w, h = 1920, 1080
	for _, name := range append([]string{"no_such_encoder"}, names...) {
		one := &Encoders{codecs: encs.codecs, names: map[string][]string{codecName: {name}}}
		enc, err := one.New(codecName, w, h)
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
	fallback := &Encoders{codecs: encs.codecs, names: map[string][]string{codecName: append([]string{"no_such_encoder"}, names...)}}
	enc, err := fallback.New(codecName, w, h)
	if err != nil {
		t.Fatalf("New did not fall back past a failing backend: %v", err)
	}
	enc.Close()
}

// A lower bit rate makes smaller units of a picture full of detail, which
// the session relies on to follow a slow link.
func TestSetBitRate(t *testing.T) { eachCodec(t, setBitRate) }

func setBitRate(t *testing.T, encs *Encoders, name string) {
	const w, h = 640, 360
	enc, err := encs.New(name, w, h)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	rate, ok := enc.(server.BitRateEncoder)
	if !ok {
		t.Fatal("the encoder cannot change its bit rate")
	}
	if got := rate.MaxBitRate(); got != defaultBitRate(w, h) {
		t.Errorf("MaxBitRate %d, want the rate it opened at, %d", got, defaultBitRate(w, h))
	}
	if err := rate.SetBitRate(0); err == nil {
		t.Error("SetBitRate(0) succeeded")
	}
	// A mosaic of 16×16 blocks of random shades, new each frame: costly at
	// full detail yet cheaper coarser, unlike finer detail or noise, which
	// OpenH264 keeps large at any rate.
	const block = 16
	seed := uint32(1)
	mosaic := func() *capture.Frame {
		f := nv12Frame(w, h, 0, 128, 128, nil)
		y := f.Frame.Data
		for by := 0; by < h; by += block {
			for bx := 0; bx < w; bx += block {
				seed = seed*1664525 + 1013904223
				v := byte(seed >> 24)
				for r := by; r < min(by+block, h); r++ {
					for c := bx; c < min(bx+block, w); c++ {
						y[r*w+c] = v
					}
				}
			}
		}
		return f
	}
	// mean encodes n frames and returns the mean size of the last
	// half, after rate control settled.
	mean := func(n int) int {
		total, counted := 0, 0
		for i := range n {
			unit, _, err := enc.Encode(mosaic(), false)
			if err != nil {
				t.Fatal(err)
			}
			if i >= n/2 {
				total += len(unit)
				counted++
			}
		}
		return total / counted
	}
	full := mean(40)
	if err := rate.SetBitRate(rate.MaxBitRate() / 16); err != nil {
		t.Fatal(err)
	}
	low := mean(40)
	t.Logf("%s: %d bytes a unit at %d bps, %d at a sixteenth", encs.names[name][0], full, rate.MaxBitRate(), low)
	if low*2 > full {
		t.Errorf("units of %d bytes at a sixteenth of the bit rate, from %d", low, full)
	}
}

func TestOrder(t *testing.T) {
	hw := func(c, name string) codec.Capability { return codec.Capability{Codec: c, Name: name, Hardware: true} }
	sw := func(c, name string) codec.Capability { return codec.Capability{Codec: c, Name: name} }
	for _, tc := range []struct {
		name   string
		caps   []codec.Capability
		codecs []string
		names  map[string][]string
	}{
		{
			name:   "macOS",
			caps:   []codec.Capability{hw("h264", "h264_videotoolbox"), hw("hevc", "hevc_videotoolbox")},
			codecs: []string{"hevc", "h264"},
			names:  map[string][]string{"h264": {"h264_videotoolbox"}, "hevc": {"hevc_videotoolbox"}},
		},
		{
			name: "Windows with NVENC",
			caps: []codec.Capability{
				hw("h264", "h264_nvenc"), hw("h264", "h264_mf"), sw("h264", "libopenh264"),
				hw("hevc", "hevc_nvenc"), sw("hevc", "hevc_mf"), hw("av1", "av1_nvenc"),
			},
			codecs: []string{"av1", "hevc", "h264"},
			names: map[string][]string{
				"h264": {"h264_nvenc", "h264_mf", "libopenh264"}, "hevc": {"hevc_nvenc", "hevc_mf"}, "av1": {"av1_nvenc"},
			},
		},
		{
			name:   "software HEVC after H.264",
			caps:   []codec.Capability{sw("h264", "h264_mf"), sw("hevc", "hevc_mf")},
			codecs: []string{"h264", "hevc"},
			names:  map[string][]string{"h264": {"h264_mf"}, "hevc": {"hevc_mf"}},
		},
		{
			name:   "hardware first",
			caps:   []codec.Capability{sw("h264", "libopenh264"), hw("h264", "h264_vaapi"), hw("av1", "av1_vaapi")},
			codecs: []string{"av1", "h264"},
			names:  map[string][]string{"h264": {"h264_vaapi", "libopenh264"}, "av1": {"av1_vaapi"}},
		},
		{
			name:   "unknown codecs dropped",
			caps:   []codec.Capability{sw("h264", "libopenh264"), hw("vp9", "vp9_qsv")},
			codecs: []string{"h264"},
			names:  map[string][]string{"h264": {"libopenh264"}, "vp9": {"vp9_qsv"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs, names := order(tc.caps)
			if !slices.Equal(codecs, tc.codecs) {
				t.Errorf("codecs %v, want %v", codecs, tc.codecs)
			}
			for c, want := range tc.names {
				if !slices.Equal(names[c], want) {
					t.Errorf("%s backends %v, want %v", c, names[c], want)
				}
			}
		})
	}
}
