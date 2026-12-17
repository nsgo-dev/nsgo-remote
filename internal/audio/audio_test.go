package audio

import (
	"context"
	"math"
	"testing"
	"time"
	"unsafe"
)

func TestConvertChannels(t *testing.T) {
	interleaved := func(pcm []float32, channels int) sample {
		return func(i, c int) float32 { return pcm[i*channels+c] }
	}
	mono := converter{channels: 1, rate: 48000}
	if got := mono.convert(nil, 2, interleaved([]float32{0.5, -0.25}, 1)); len(got) != 4 || got[0] != 0.5 || got[1] != 0.5 || got[3] != -0.25 {
		t.Errorf("mono: %v", got)
	}
	// 5.1: front left and right, center, low frequency, back left and right.
	surround := converter{channels: 6, rate: 48000}
	got := surround.convert(nil, 1, interleaved([]float32{0.1, 0.2, 0.4, 1, 0.3, -0.3}, 6))
	const half = 0.70710678
	wantL, wantR := 0.1+0.4*half+0.3*half, 0.2+0.4*half-0.3*half
	if math.Abs(float64(got[0])-wantL) > 1e-6 || math.Abs(float64(got[1])-wantR) > 1e-6 {
		t.Errorf("5.1: %v, want %v %v without the low frequency", got, wantL, wantR)
	}
}

// TestConvertRate checks a 44.1 kHz tone comes out at 48 kHz in step,
// however the system cuts it.
func TestConvertRate(t *testing.T) {
	v := converter{channels: 2, rate: 44100}
	var out []float32
	const tone = 1000.0
	n := 0
	for _, size := range []int{441, 1, 100, 4410, 333, 38815} {
		pcm := make([]float32, size*2)
		for i := range size {
			s := float32(math.Sin(2 * math.Pi * tone * float64(n+i) / 44100))
			pcm[2*i], pcm[2*i+1] = s, -s
		}
		out = v.convert(out, size, func(i, c int) float32 { return pcm[i*2+c] })
		n += size
	}
	if got := len(out) / 2; math.Abs(float64(got)-48000) > 2 {
		t.Errorf("a second at 44.1 kHz became %d frames", got)
	}
	for i := 0; i+1 < len(out)/2; i++ {
		want := math.Sin(2 * math.Pi * tone * float64(i) / 48000)
		if math.Abs(float64(out[2*i])-want) > 0.01 || out[2*i+1] != -out[2*i] {
			t.Fatalf("frame %d is %v, %v; want %v", i, out[2*i], out[2*i+1], want)
		}
	}
}

// TestQueue checks a capture never blocks its system's callback: a reader
// that falls behind loses the oldest chunks, then hears why it ended.
func TestQueue(t *testing.T) {
	q := newQueue()
	base := time.Now()
	for i := range maxChunks + 10 {
		q.put([]float32{float32(i), 0}, base.Add(time.Duration(i)))
	}
	q.put(nil, base)
	ctx := context.Background()
	for i := 10; i < maxChunks+10; i++ {
		pcm, at, err := q.Read(ctx)
		if err != nil || pcm[0] != float32(i) || !at.Equal(base.Add(time.Duration(i))) {
			t.Fatalf("read %v at %v, %v; want chunk %d", pcm, at.Sub(base), err, i)
		}
	}
	q.fail(context.Canceled)
	if _, _, err := q.Read(ctx); err != context.Canceled {
		t.Errorf("after failing: %v", err)
	}
	cancel, stop := context.WithCancel(ctx)
	stop()
	if _, _, err := newQueue().Read(cancel); err != context.Canceled {
		t.Errorf("a canceled read: %v", err)
	}
}

func TestReadFormats(t *testing.T) {
	i16 := []int16{-32768, 16384, 0, 32767}
	v := converter{channels: 2, rate: 48000, format: sampleInt16}
	got := v.convert(nil, 2, v.read(unsafe.Pointer(&i16[0]), 2))
	if got[0] != -1 || got[1] != 0.5 || got[2] != 0 || got[3] < 0.9999 {
		t.Errorf("16-bit: %v", got)
	}
	i32 := []int32{math.MinInt32, 1 << 30}
	v = converter{channels: 2, rate: 48000, format: sampleInt32}
	if got := v.convert(nil, 1, v.read(unsafe.Pointer(&i32[0]), 1)); got[0] != -1 || got[1] != 0.5 {
		t.Errorf("32-bit: %v", got)
	}
	f32 := []float32{0.25, -0.75}
	v = converter{channels: 1, rate: 48000}
	if got := v.convert(nil, 2, v.read(unsafe.Pointer(&f32[0]), 2)); got[0] != 0.25 || got[3] != -0.75 {
		t.Errorf("float: %v", got)
	}
}
