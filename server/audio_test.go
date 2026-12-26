package server_test

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"slices"

	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// audioSource hands each capture the chunks a test sends; the first fail
// opens fail, and a capture ends when the test closes ended.
type audioSource struct {
	chunks chan []float32
	fail   atomic.Int64
	opens  atomic.Int64
	mu     sync.Mutex
	ended  chan struct{}
}

func newAudioSource() *audioSource {
	return &audioSource{chunks: make(chan []float32, 1024), ended: make(chan struct{})}
}

func (a *audioSource) Open() (server.AudioCapture, error) {
	a.opens.Add(1)
	if a.fail.Add(-1) >= 0 {
		return nil, errors.New("no output device")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return &audioCapture{a: a, ended: a.ended}, nil
}

// endCapture ends the capture running, as a changed output device does.
func (a *audioSource) endCapture() {
	a.mu.Lock()
	close(a.ended)
	a.ended = make(chan struct{})
	a.mu.Unlock()
}

type audioCapture struct {
	a     *audioSource
	ended chan struct{}
}

func (c *audioCapture) Read(ctx context.Context) ([]float32, time.Time, error) {
	select {
	case pcm := <-c.a.chunks:
		return pcm, time.Now(), nil
	case <-c.ended:
		return nil, time.Time{}, errors.New("the device went away")
	case <-ctx.Done():
		return nil, time.Time{}, ctx.Err()
	}
}

func (c *audioCapture) Close() error { return nil }

// fakeAudio encodes a frame as its first sample and decodes it into a frame
// of that sample, so a test hears what it sent without a codec.
type fakeAudio struct{ encoded, decoded atomic.Int64 }

func (f *fakeAudio) Encode(frame []float32) ([]byte, error) {
	if len(frame) != server.AudioFrame*server.AudioChannels {
		return nil, errors.New("not a frame")
	}
	f.encoded.Add(1)
	return binary.BigEndian.AppendUint32(nil, math.Float32bits(frame[0])), nil
}

func (f *fakeAudio) Decode(pkt []byte) ([]float32, error) {
	f.decoded.Add(1)
	pcm := make([]float32, server.AudioFrame*server.AudioChannels)
	v := math.Float32frombits(binary.BigEndian.Uint32(pkt))
	for i := range pcm {
		pcm[i] = v
	}
	return pcm, nil
}

func (f *fakeAudio) Close() error { return nil }

// audioFixture is a server and a client playing sound through fakes.
type audioFixture struct {
	*fixture
	source *audioSource
	codec  *fakeAudio
}

func newAudioFixture(encoder func() (server.AudioEncoder, error)) *audioFixture {
	f := &audioFixture{fixture: newFixture(), source: newAudioSource(), codec: &fakeAudio{}}
	if encoder == nil {
		encoder = func() (server.AudioEncoder, error) { return f.codec, nil }
	}
	f.server = server.New(server.Config{
		Capturer: f.capture, Encoders: f.encoders, Injector: f.injector,
		Display: f.display, Cursor: f.cursor,
		Audio: f.source, AudioEncoder: encoder,
	})
	return f
}

func (f *audioFixture) connect(t *testing.T, cfg client.Config) *client.Session {
	t.Helper()
	cfg.Decoders, cfg.Presenter, cfg.Width, cfg.Height = f.decoders, f.present, 1280, 800
	if cfg.AudioDecoder == nil {
		cfg.AudioDecoder = func() (client.AudioDecoder, error) { return f.codec, nil }
	}
	s, err := client.Connect(f.serve(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// level is a frame of v.
func level(v float32) []float32 {
	pcm := make([]float32, server.AudioFrame*server.AudioChannels)
	for i := range pcm {
		pcm[i] = v
	}
	return pcm
}

// listen pulls the session's sound as an output does, every 10 ms, until
// done returns true or a few seconds pass, and returns what it heard.
func listen(t *testing.T, s *client.Session, done func(heard []float32) bool) []float32 {
	t.Helper()
	var heard []float32
	buf := make([]float32, 480*client.AudioChannels)
	deadline := time.Now().Add(5 * time.Second)
	for !done(heard) {
		if time.Now().After(deadline) {
			t.Fatalf("heard %d samples, the last %v", len(heard), heard[len(heard)-4:])
		}
		s.RenderAudio(buf)
		heard = append(heard, buf...)
		time.Sleep(10 * time.Millisecond)
	}
	return heard
}

func heardLevel(v float32) func([]float32) bool {
	return func(heard []float32) bool {
		for _, x := range heard {
			if x == v {
				return true
			}
		}
		return false
	}
}

// play sends the levels to the source a 10 ms frame at a time, as a
// capture delivers them.
func (a *audioSource) play(levels ...float32) {
	go func() {
		start := time.Now()
		for i, v := range levels {
			a.chunks <- level(v)
			time.Sleep(time.Until(start.Add(time.Duration(i+1) * 10 * time.Millisecond)))
		}
	}()
}

// TestAudioStreams sends the server's sound to a client, which plays it in
// order, silences it while muted, and hears it again once the capture
// recovers from failing to open and from ending.
func TestAudioStreams(t *testing.T) {
	useHeartbeats(t, fast)
	defer server.SetAudioRetry(10 * time.Millisecond)()
	f := newAudioFixture(nil)
	f.source.fail.Store(1)
	s := f.connect(t, client.Config{})
	if !s.HasAudio() {
		t.Fatal("the session has no sound")
	}
	time.Sleep(50 * time.Millisecond) // past the failed open's retry
	var levels []float32
	for i := 1; i <= 100; i++ {
		levels = append(levels, float32(i)/100)
	}
	f.source.play(levels...)
	heard := listen(t, s, heardLevel(1))
	last := float32(0)
	for _, x := range heard {
		if x == 0 {
			// Silence follows the last level, and fills a gap where this machine was too busy to send or pull in time. TestAudioNoDriftOverAnHour and its neighbors in the client check the timing, on a clock of their own.
			continue
		}
		// Interpolation between frames may overshoot a little.
		if x < last-0.005 {
			t.Fatalf("heard %v after %v", x, last)
		}
		last = max(last, x)
	}
	if n := f.source.opens.Load(); n != 2 {
		t.Errorf("opened %d captures, want one failing and one", n)
	}

	s.SetMuted(true)
	if !s.Muted() {
		t.Error("Muted after SetMuted(true) is false")
	}
	f.source.play(slices.Repeat([]float32{0.25}, 50)...)
	if heard := listen(t, s, func(h []float32) bool { return len(h) > 48000 }); heardLevel(0.25)(heard) {
		t.Error("heard sound while muted")
	}
	s.SetMuted(false)

	f.source.endCapture()
	time.Sleep(50 * time.Millisecond)
	f.source.play(slices.Repeat([]float32{0.75}, 100)...)
	listen(t, s, heardLevel(0.75))
	if n := f.source.opens.Load(); n != 3 {
		t.Errorf("opened %d captures, want another after one ended", n)
	}
}

// TestAudioRealOpus streams a tone through NSGo Media's Opus encoder and
// decoder and checks the client plays it.
func TestAudioRealOpus(t *testing.T) {
	enc, err := server.NewOpusEncoder()
	if err != nil {
		t.Skipf("no Opus encoder: %v", err)
	}
	enc.Close()
	useHeartbeats(t, fast)
	f := newAudioFixture(server.NewOpusEncoder)
	s := f.connect(t, client.Config{AudioDecoder: client.NewOpusDecoder})
	const tone = 440.0
	go func() {
		start := time.Now()
		for i := 0; i < 150; i++ {
			pcm := make([]float32, server.AudioFrame*server.AudioChannels)
			for k := range server.AudioFrame {
				v := float32(0.5 * math.Sin(2*math.Pi*tone*float64(i*server.AudioFrame+k)/server.AudioSampleRate))
				pcm[2*k], pcm[2*k+1] = v, v
			}
			f.source.chunks <- pcm
			time.Sleep(time.Until(start.Add(time.Duration(i+1) * 10 * time.Millisecond)))
		}
	}()
	heard := listen(t, s, func(h []float32) bool {
		n := 0
		for i := 0; i < len(h); i += 2 {
			if math.Abs(float64(h[i])) > 0.05 {
				n++
			}
		}
		return n > 48000/2
	})
	// Count the zero crossings of the loud stretch's left channel.
	var left []float64
	for i := 0; i < len(heard); i += 2 {
		left = append(left, float64(heard[i]))
	}
	from := 0
	for from < len(left) && math.Abs(left[from]) < 0.3 {
		from++
	}
	loud := left[from:min(len(left), from+48000/2)]
	crossings, sum := 0, 0.0
	for i := 1; i < len(loud); i++ {
		if (loud[i-1] < 0) != (loud[i] < 0) {
			crossings++
		}
		sum += loud[i] * loud[i]
	}
	freq := float64(crossings) / 2 / (float64(len(loud)) / server.AudioSampleRate)
	rms := math.Sqrt(sum / float64(len(loud)))
	if math.Abs(freq-tone) > 15 {
		t.Errorf("heard %.0f Hz, want %.0f", freq, tone)
	}
	if rms < 0.25 || rms > 0.45 {
		t.Errorf("heard an RMS of %.2f, want the tone's 0.35", rms)
	}
}

// TestNoAudio checks a client that plays no sound gets none and the server
// never captures it, and a server without sound offers none.
func TestNoAudio(t *testing.T) {
	useHeartbeats(t, fast)
	f := newAudioFixture(nil)
	s := f.connect(t, client.Config{NoAudio: true})
	if s.HasAudio() {
		t.Error("a client without sound has it")
	}
	f.capture.frames <- &frame{n: 1, w: 64, h: 40, at: time.Now()}
	receive(t, f.present.pictures)
	if n := f.source.opens.Load(); n != 0 {
		t.Errorf("the server captured the sound %d times for a client without it", n)
	}

	g := newFixture()
	if g.connect(t, g.serve()).HasAudio() {
		t.Error("a server without sound offers it")
	}
}

// TestAudioOldClient checks a client from before sound, which never lists
// CapAudio, gets no sound packets, and that a server without an encoder
// goes on without sound.
func TestAudioOldClient(t *testing.T) {
	useHeartbeats(t, fast)
	f := newAudioFixture(nil)
	a := f.serve()
	conn, hello, err := wire.Open(a, wire.Hello{Codecs: []string{"h264"}, View: wire.View{Width: 64, Height: 40, Scale: 1}}, wire.DefaultHeartbeats)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close("done")
	if !hello.Capabilities.Has(wire.CapAudio) {
		t.Error("the server does not offer its sound")
	}
	for range 20 {
		f.source.chunks <- level(0.5)
	}
	f.capture.frames <- &frame{n: 1, w: 64, h: 40, at: time.Now()}
	got := make(chan wire.Type, 64)
	go func() {
		for {
			m, err := conn.Receive()
			if err != nil {
				close(got)
				return
			}
			got <- m.Type()
		}
	}()
	timeout := time.After(300 * time.Millisecond)
	for wait := true; wait; {
		select {
		case typ := <-got:
			if typ == wire.TypeAudio {
				t.Fatal("a client from before sound got a sound packet")
			}
		case <-timeout:
			wait = false
		}
	}
	if n := f.source.opens.Load(); n != 0 {
		t.Errorf("the server captured the sound %d times for a client without it", n)
	}

	g := newAudioFixture(func() (server.AudioEncoder, error) { return nil, errors.New("no libopus") })
	s := g.connect(t, client.Config{})
	g.capture.frames <- &frame{n: 1, w: 64, h: 40, at: time.Now()}
	receive(t, g.present.pictures)
	g.source.chunks <- level(0.5)
	if n := g.source.opens.Load(); n != 0 {
		t.Errorf("captured without an encoder %d times", n)
	}
	s.Key(4, true)
	if got := receive(t, g.injector.events); got != "key 0x4 true" {
		t.Errorf("injected %q", got)
	}
}

// TestAudioFramer checks captured chunks of any size become 10 ms frames
// timed by the samples counted, which follow the capture's times without
// their jitter, and that a gap starts the frames over at the capture's time.
func TestAudioFramer(t *testing.T) {
	base := time.Now()
	var chunks [][]float32
	var at []time.Time
	// 1 s of 7 ms reads, each read's time off by up to ±3 ms, then a
	// second's gap.
	n := 0
	for i := range 143 {
		chunk := make([]float32, 336*server.AudioChannels)
		for k := range 336 {
			chunk[2*k] = float32(n + k)
		}
		jitter := time.Duration((i*7919)%7-3) * time.Millisecond
		chunks = append(chunks, chunk)
		at = append(at, base.Add(time.Duration(n)*time.Second/server.AudioSampleRate+jitter))
		n += 336
	}
	chunks = append(chunks, level(-1))
	at = append(at, base.Add(2*time.Second))
	first, times := server.FrameAudio(chunks, at)
	if len(first) != n/server.AudioFrame+1 {
		t.Fatalf("%d frames, want %d", len(first), n/server.AudioFrame+1)
	}
	for i := range len(first) - 1 {
		if first[i] != float32(i*server.AudioFrame) {
			t.Fatalf("frame %d starts at sample %v", i, first[i])
		}
		want := base.Add(time.Duration(i) * 10 * time.Millisecond)
		if d := times[i].Sub(want); d > 3*time.Millisecond || d < -3*time.Millisecond {
			t.Errorf("frame %d is off by %v", i, d)
		}
	}
	if last := len(first) - 1; first[last] != -1 || !times[last].Equal(base.Add(2*time.Second)) {
		t.Errorf("after the gap: %v at %v", first[last], times[last].Sub(base))
	}
}
