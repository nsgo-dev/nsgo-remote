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

func TestConvertInterleavedAndPlanarParity(t *testing.T) {
	chunks := []int{1, 17, 257, 441}
	for _, rate := range []int{48000, 44100, 96000} {
		for _, ch := range []int{1, 2, 6} {
			refConv := converter{channels: ch, rate: rate, format: sampleFloat32}
			fastConv := converter{channels: ch, rate: rate, format: sampleFloat32}
			planarConv := converter{channels: ch, rate: rate, format: sampleFloat32}
			ref16 := converter{channels: ch, rate: rate, format: sampleInt16}
			fast16 := converter{channels: ch, rate: rate, format: sampleInt16}
			ref32 := converter{channels: ch, rate: rate, format: sampleInt32}
			fast32 := converter{channels: ch, rate: rate, format: sampleInt32}

			for ci, n := range chunks {
				// float32 interleaved & planar
				f32 := make([]float32, n*ch)
				planes := make([][]float32, ch)
				for c := range ch {
					planes[c] = make([]float32, n)
				}
				for i := range n {
					for c := range ch {
						v := float32((((i+ci*13)*17+c*31)%100)-50) * 0.015
						f32[i*ch+c] = v
						planes[c][i] = v
					}
				}
				ref := refConv.convert(nil, n, refConv.read(unsafe.Pointer(&f32[0]), n))
				gotInter := fastConv.convertInterleaved(nil, unsafe.Pointer(&f32[0]), n)
				gotPlanar := planarConv.convertPlanarFloat32(nil, planes, n)
				if len(gotInter) != len(ref) || len(gotPlanar) != len(ref) {
					t.Fatalf("f32 rate=%d ch=%d chunk=%d len mismatch: %d/%d vs %d", rate, ch, ci, len(gotInter), len(gotPlanar), len(ref))
				}
				for i := range ref {
					if gotInter[i] != ref[i] {
						t.Fatalf("f32 interleaved rate=%d ch=%d chunk=%d [%d]=%v want %v", rate, ch, ci, i, gotInter[i], ref[i])
					}
					if gotPlanar[i] != ref[i] {
						t.Fatalf("f32 planar rate=%d ch=%d chunk=%d [%d]=%v want %v", rate, ch, ci, i, gotPlanar[i], ref[i])
					}
				}

				// int16 interleaved
				i16 := make([]int16, n*ch)
				for i := range i16 {
					i16[i] = int16(((i+ci*7)*257)%65535 - 32768)
				}
				want16 := ref16.convert(nil, n, ref16.read(unsafe.Pointer(&i16[0]), n))
				got16 := fast16.convertInterleaved(nil, unsafe.Pointer(&i16[0]), n)
				if len(got16) != len(want16) {
					t.Fatalf("i16 rate=%d ch=%d chunk=%d len %d want %d", rate, ch, ci, len(got16), len(want16))
				}
				for i := range want16 {
					if math.Abs(float64(got16[i]-want16[i])) > 1e-6 {
						t.Fatalf("i16 rate=%d ch=%d chunk=%d [%d]=%v want %v", rate, ch, ci, i, got16[i], want16[i])
					}
				}

				// int32 interleaved
				i32 := make([]int32, n*ch)
				for i := range i32 {
					i32[i] = int32((i+ci*11)*16777213 - (1 << 30))
				}
				want32 := ref32.convert(nil, n, ref32.read(unsafe.Pointer(&i32[0]), n))
				got32 := fast32.convertInterleaved(nil, unsafe.Pointer(&i32[0]), n)
				if len(got32) != len(want32) {
					t.Fatalf("i32 rate=%d ch=%d chunk=%d len %d want %d", rate, ch, ci, len(got32), len(want32))
				}
				for i := range want32 {
					if math.Abs(float64(got32[i]-want32[i])) > 1e-6 {
						t.Fatalf("i32 rate=%d ch=%d chunk=%d [%d]=%v want %v", rate, ch, ci, i, got32[i], want32[i])
					}
				}
			}
		}
	}
}
