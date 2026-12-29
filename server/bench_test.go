package server

import (
	"sync"
	"testing"
	"time"
)

func TestInputQueueRingGrowthAndWrap(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{})
	const total = 300
	var mu sync.Mutex
	var got []uint16
	done := make(chan struct{})
	inj := &orderInjector{
		gate:    gate,
		started: started,
		onKey: func(u uint16) {
			mu.Lock()
			got = append(got, u)
			if len(got) == total {
				close(done)
			}
			mu.Unlock()
		},
	}
	q := newInputQueue(inj, nil, nil)
	q.push(inputEvent{kind: inputKey, usage: 0, down: true})
	<-started
	for i := 1; i < total; i++ {
		q.push(inputEvent{kind: inputKey, usage: uint16(i), down: i&1 == 0})
	}
	close(gate)
	<-done
	q.close()
	for i := range total {
		if got[i] != uint16(i) {
			t.Fatalf("event %d: got usage %d, want %d", i, got[i], i)
		}
	}
}

type orderInjector struct {
	gate    chan struct{}
	started chan struct{}
	gated   bool
	onKey   func(uint16)
}

func (o *orderInjector) Key(u uint16, _ bool) {
	if !o.gated {
		o.gated = true
		close(o.started)
		<-o.gate
	}
	o.onKey(u)
}
func (o *orderInjector) Text(string)                    {}
func (o *orderInjector) Pointer(int, int, Buttons)      {}
func (o *orderInjector) Wheel(int, int)                 {}
func (o *orderInjector) PointerDelta(int, int, Buttons) {}

func BenchmarkCaptureHub_Snapshot(b *testing.B) {
	hub := newCaptureHub(nil, nil)
	s1 := &session{codec: "h264"}
	s2 := &session{codec: "h264"}
	s3 := &session{codec: "hevc"}
	hub.streams["h264"] = &codecStream{codec: "h264", sessions: map[*session]struct{}{s1: {}, s2: {}}}
	hub.streams["hevc"] = &codecStream{codec: "hevc", sessions: map[*session]struct{}{s3: {}}}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		snap := hub.snapshot()
		if len(snap) != 2 {
			b.Fatal("unexpected snap len")
		}
	}
}

func BenchmarkInputQueue_Burst256(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		gate := make(chan struct{})
		started := make(chan struct{})
		inj := &gatedBenchInjector{gate: gate, started: started, want: 256, done: make(chan struct{})}
		q := newInputQueue(inj, nil, nil)
		q.push(inputEvent{kind: inputKey, usage: 0x04, down: true})
		<-started
		b.StartTimer()
		for i := range 256 {
			q.push(inputEvent{kind: inputKey, usage: uint16(i), down: i&1 == 0})
		}
		close(gate)
		<-inj.done
		b.StopTimer()
		q.close()
	}
}

type gatedBenchInjector struct {
	gate    chan struct{}
	started chan struct{}
	done    chan struct{}
	gated   bool
	want    int
	seen    int
}

func (g *gatedBenchInjector) Key(uint16, bool) {
	if !g.gated {
		g.gated = true
		close(g.started)
		<-g.gate
		return
	}
	g.seen++
	if g.seen == g.want {
		close(g.done)
	}
}
func (g *gatedBenchInjector) Text(string)                    {}
func (g *gatedBenchInjector) Pointer(int, int, Buttons)      {}
func (g *gatedBenchInjector) Wheel(int, int)                 {}
func (g *gatedBenchInjector) PointerDelta(int, int, Buttons) {}

func BenchmarkAudioFramer_Add(b *testing.B) {
	var f audioFramer
	pcm := make([]float32, AudioFrame*AudioChannels)
	t0 := time.Now()
	b.SetBytes(int64(len(pcm) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		f.add(pcm, t0.Add(time.Duration(i)*10*time.Millisecond), func(frame []float32, _ time.Time) {
			if len(frame) != AudioFrame*AudioChannels {
				b.Fatal("bad frame")
			}
		})
	}
}

func BenchmarkAudioFramer_Add_Unaligned512(b *testing.B) {
	var f audioFramer
	const chunkFrames = 512
	pcm := make([]float32, chunkFrames*AudioChannels)
	t0 := time.Now()
	step := samplesDuration(chunkFrames)
	b.SetBytes(int64(len(pcm) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		f.add(pcm, t0.Add(time.Duration(i)*step), func(frame []float32, _ time.Time) {
			if len(frame) != AudioFrame*AudioChannels {
				b.Fatal("bad frame")
			}
		})
	}
}

func TestAudioFramerUnalignedParity(t *testing.T) {
	var f audioFramer
	t0 := time.Unix(1_700_000_000, 0)
	// Feed mixed unaligned chunk sizes (512, 100, 1024, 37) and verify sample
	// continuity across every emitted 480-frame packet.
	chunks := []int{512, 100, 1024, 37, 512, 512, 480, 200}
	var got []float32
	var totalIn int
	for _, frames := range chunks {
		pcm := make([]float32, frames*AudioChannels)
		for i := range pcm {
			pcm[i] = float32(totalIn*AudioChannels + i)
		}
		at := t0.Add(samplesDuration(totalIn))
		f.add(pcm, at, func(frame []float32, _ time.Time) {
			if len(frame) != AudioFrame*AudioChannels {
				t.Fatalf("frame len %d, want %d", len(frame), AudioFrame*AudioChannels)
			}
			got = append(got, frame...)
		})
		totalIn += frames
	}
	wantFrames := (totalIn / AudioFrame) * AudioFrame
	if len(got) != wantFrames*AudioChannels {
		t.Fatalf("emitted %d samples, want %d", len(got), wantFrames*AudioChannels)
	}
	for i, v := range got {
		if v != float32(i) {
			t.Fatalf("sample %d = %v, want %v", i, v, float32(i))
		}
	}
}
