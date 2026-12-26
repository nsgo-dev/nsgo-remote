package server_test

import (
	"context"
	"encoding/binary"
	"image"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/adapt"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// screen is a capturer of a screen changing at 60 fps: Next returns a new
// frame on the next refresh, or at once when one went by meanwhile, as a
// capturer keeping the newest frame does. It notes when each was captured.
type screen struct {
	mu   sync.Mutex
	n    int
	next time.Time
	at   [256]time.Time
}

const refresh = time.Second / 60

func (s *screen) Next(ctx context.Context) (server.Frame, error) {
	s.mu.Lock()
	wait := time.Until(s.next)
	s.mu.Unlock()
	if wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.n++
	s.at[s.n%256] = now
	s.next = now.Add(refresh)
	return &frame{n: s.n, w: 64, h: 40, at: now}, nil
}

func (s *screen) captured(n int) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.at[n%256]
}

// rateEncoders make encoders whose units are as large as their bit rate
// spreads over 60 fps, keyframes three times that, in the fake decoder's
// format.
type rateEncoders struct {
	max   int
	mu    sync.Mutex
	rates []int // every bit rate set
	rate  atomic.Int64
}

func (e *rateEncoders) Codecs() []string { return []string{"h264"} }

func (e *rateEncoders) New(string, int, int) (server.Encoder, error) {
	e.rate.Store(int64(e.max))
	return &rateEncoder{e: e, first: true}, nil
}

type rateEncoder struct {
	e     *rateEncoders
	first bool
	seq   uint32
}

func (c *rateEncoder) MaxBitRate() int { return c.e.max }

func (c *rateEncoder) SetBitRate(bps int) error {
	c.e.mu.Lock()
	c.e.rates = append(c.e.rates, bps)
	c.e.mu.Unlock()
	c.e.rate.Store(int64(bps))
	return nil
}

func (c *rateEncoder) Encode(f server.Frame, key bool) ([]byte, bool, error) {
	key = key || c.first
	c.first = false
	size := int(c.e.rate.Load()) / 8 / 60
	if key {
		size *= 3
	}
	c.seq++
	unit := make([]byte, max(size, 13))
	binary.BigEndian.PutUint32(unit, c.seq)
	binary.BigEndian.PutUint32(unit[4:], c.seq-1)
	if key {
		unit[8] = 1
	}
	binary.BigEndian.PutUint32(unit[9:], uint32(f.(*frame).n))
	return unit, key, nil
}

func (c *rateEncoder) Close() error { return nil }

// throttle is the server's end of a stream whose server-to-client direction
// goes through a buffer of size bytes drained at rate bytes a second, as a
// slow link behind a socket's buffer; the other direction is direct.
type throttle struct {
	net.Conn
	rate   atomic.Int64
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	size   int
	closed bool
}

func newThrottle(conn net.Conn, size int, rate int64) *throttle {
	t := &throttle{Conn: conn, size: size}
	t.cond = sync.NewCond(&t.mu)
	t.rate.Store(rate)
	go t.drain()
	return t
}

func (t *throttle) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for n < len(p) {
		for !t.closed && len(t.buf) >= t.size {
			t.cond.Wait()
		}
		if t.closed {
			return n, net.ErrClosed
		}
		k := min(len(p)-n, t.size-len(t.buf))
		t.buf = append(t.buf, p[n:n+k]...)
		n += k
	}
	return n, nil
}

func (t *throttle) Close() error {
	t.mu.Lock()
	t.closed = true
	t.cond.Broadcast()
	t.mu.Unlock()
	return t.Conn.Close()
}

// drain moves the buffer's bytes to the client at the rate.
func (t *throttle) drain() {
	const tick = 2 * time.Millisecond
	last := time.Now()
	var budget float64
	for {
		time.Sleep(tick)
		now := time.Now()
		rate := float64(t.rate.Load())
		budget = min(budget+rate*now.Sub(last).Seconds(), rate*tick.Seconds()*4)
		last = now
		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			return
		}
		n := min(int(budget), len(t.buf))
		out := slices.Clone(t.buf[:n])
		t.buf = t.buf[n:]
		t.cond.Broadcast()
		t.mu.Unlock()
		budget -= float64(n)
		if n > 0 {
			if _, err := t.Conn.Write(out); err != nil {
				return
			}
		}
	}
}

// arrivals records when each picture arrived and its latency from capture.
type arrivals struct {
	s  *screen
	mu sync.Mutex
	at []time.Time
	by []time.Duration
}

func (a *arrivals) Picture(img image.Image) {
	now := time.Now()
	lat := now.Sub(a.s.captured(int(img.(*image.Gray).Pix[0])))
	a.mu.Lock()
	a.at, a.by = append(a.at, now), append(a.by, lat)
	a.mu.Unlock()
}
func (a *arrivals) CursorShape(client.CursorShape) {}
func (a *arrivals) CursorPosition(int, int, bool)  {}

// since returns the latencies of the pictures that arrived after t, sorted,
// and the longest time without one.
func (a *arrivals) since(t time.Time) (lat []time.Duration, gap time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	last := t
	for i, at := range a.at {
		if at.Before(t) {
			continue
		}
		lat = append(lat, a.by[i])
		gap = max(gap, at.Sub(last))
		last = at
	}
	slices.Sort(lat)
	return lat, max(gap, time.Since(last))
}

func percentile(lat []time.Duration, p int) time.Duration {
	if len(lat) == 0 {
		return 0
	}
	return lat[(len(lat)-1)*p/100]
}

// TestThrottledLink streams a screen changing at 60 fps at 8 Mbps, a
// megabyte a second, through a link that falls to 60 KB/s behind a 64 KB
// buffer, a second of latency when full, and back: while it is slow the
// picture keeps coming with bounded latency at a lower bit rate and frame
// rate, and both return once it is fast again.
func TestThrottledLink(t *testing.T) {
	// Heartbeats outlast a full buffer, and decisions come fast.
	useHeartbeats(t, wire.Heartbeats{Interval: 20 * time.Millisecond, Timeout: 10 * time.Second})
	t.Cleanup(server.SetAdapt(adapt.Config{Window: 50 * time.Millisecond, Recover: 150 * time.Millisecond}))
	const fast, slow = 8 << 20, 60 << 10
	scr := &screen{}
	enc := &rateEncoders{max: 8_000_000}
	a, b := net.Pipe()
	link := newThrottle(b, 64<<10, fast)
	srv := server.New(server.Config{Capturer: scr, Encoders: enc, Injector: &injector{events: make(chan string, 64)}, Display: &display{follows: make(chan string, 16)}})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, link) }()
	got := &arrivals{s: scr}
	s, err := client.Connect(a, client.Config{Decoders: &decoders{codecs: []string{"h264"}}, Presenter: got, Width: 64, Height: 40, Scale: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		s.Close()
		cancel()
		<-served
	}()

	time.Sleep(time.Second)
	lat, gap := got.since(time.Now().Add(-500 * time.Millisecond))
	t.Logf("fast: %d pictures in 0.5 s, median %v, 95th %v, longest gap %v", len(lat), percentile(lat, 50), percentile(lat, 95), gap)
	if len(lat) < 20 {
		t.Errorf("%d pictures in half a second on the fast link", len(lat))
	}

	link.rate.Store(slow)
	// The buffer the full rate filled drains, a second even with nothing
	// sent, after the bit rate and frame rate fall.
	time.Sleep(3 * time.Second)
	settled := time.Now()
	time.Sleep(2 * time.Second)
	lat, gap = got.since(settled)
	t.Logf("slow: %d pictures in 2 s, median %v, 95th %v, longest gap %v", len(lat), percentile(lat, 50), percentile(lat, 95), gap)
	if p := percentile(lat, 95); p > 300*time.Millisecond {
		t.Errorf("95th percentile latency %v on the slow link, want it bounded", p)
	}
	if len(lat) < 10 || gap > 600*time.Millisecond {
		t.Errorf("%d pictures in 2 s with gaps up to %v: the picture stalled", len(lat), gap)
	}
	enc.mu.Lock()
	least := slices.Min(append([]int{enc.max}, enc.rates...))
	enc.mu.Unlock()
	if least > enc.max/4 {
		t.Errorf("the least bit rate set was %d bps of %d", least, enc.max)
	}

	link.rate.Store(fast)
	recovered := time.Now()
	for enc.rate.Load() < int64(enc.max) && time.Since(recovered) < 10*time.Second {
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("the bit rate recovered in %v", time.Since(recovered))
	if r := enc.rate.Load(); r != int64(enc.max) {
		t.Fatalf("bit rate %d ten seconds after the link recovered, want %d", r, enc.max)
	}
	time.Sleep(time.Second)
	lat, _ = got.since(time.Now().Add(-500 * time.Millisecond))
	t.Logf("recovered: %d pictures in 0.5 s, median %v, 95th %v", len(lat), percentile(lat, 50), percentile(lat, 95))
	if len(lat) < 20 || percentile(lat, 95) > 100*time.Millisecond {
		t.Errorf("%d pictures in half a second after recovery, 95th percentile %v; want the full frame rate", len(lat), percentile(lat, 95))
	}
}

// TestSharpOnASlowLink streams the same screen to a client that prefers a
// sharp picture through a third of the rate it needs: fewer pictures come,
// each at the full bit rate.
func TestSharpOnASlowLink(t *testing.T) {
	useHeartbeats(t, wire.Heartbeats{Interval: 20 * time.Millisecond, Timeout: 10 * time.Second})
	t.Cleanup(server.SetAdapt(adapt.Config{Window: 50 * time.Millisecond, Recover: 150 * time.Millisecond}))
	scr := &screen{}
	enc := &rateEncoders{max: 8_000_000}
	a, b := net.Pipe()
	link := newThrottle(b, 64<<10, 8<<20)
	srv := server.New(server.Config{Capturer: scr, Encoders: enc, Injector: &injector{events: make(chan string, 64)}, Display: &display{follows: make(chan string, 16)}})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, link) }()
	got := &arrivals{s: scr}
	s, err := client.Connect(a, client.Config{Decoders: &decoders{codecs: []string{"h264"}}, Presenter: got, Width: 64, Height: 40, Scale: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		s.Close()
		cancel()
		<-served
	}()
	if err := s.PreferSharp(true); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	link.rate.Store(330 << 10)
	time.Sleep(time.Second)
	settled := time.Now()
	time.Sleep(time.Second)
	lat, gap := got.since(settled)
	t.Logf("%d pictures in 1 s, 95th %v, longest gap %v", len(lat), percentile(lat, 95), gap)
	if len(lat) < 4 || len(lat) > 40 {
		t.Errorf("%d pictures in a second, want fewer than on a clear link and no stall", len(lat))
	}
	enc.mu.Lock()
	defer enc.mu.Unlock()
	if len(enc.rates) > 0 {
		t.Errorf("the bit rate changed to %v while the client prefers a sharp picture", enc.rates)
	}
}

// TestSaveData streams a busy screen over a clear link to a client that saves
// data: a third of the pictures come, at a lower bit rate, and all of them
// again once it no longer does.
func TestSaveData(t *testing.T) {
	useHeartbeats(t, wire.Heartbeats{Interval: 20 * time.Millisecond, Timeout: 10 * time.Second})
	t.Cleanup(server.SetAdapt(adapt.Config{Window: 50 * time.Millisecond, Recover: 50 * time.Millisecond}))
	scr := &screen{}
	enc := &rateEncoders{max: 8_000_000}
	a, b := net.Pipe()
	srv := server.New(server.Config{Capturer: scr, Encoders: enc, Injector: &injector{events: make(chan string, 64)}, Display: &display{follows: make(chan string, 16)}})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, b) }()
	got := &arrivals{s: scr}
	s, err := client.Connect(a, client.Config{Decoders: &decoders{codecs: []string{"h264"}}, Presenter: got, Width: 64, Height: 40, Scale: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		s.Close()
		cancel()
		<-served
	}()
	second := func() int {
		time.Sleep(500 * time.Millisecond)
		from := time.Now()
		time.Sleep(time.Second)
		lat, _ := got.since(from)
		return len(lat)
	}
	if err := s.SaveData(true); err != nil {
		t.Fatal(err)
	}
	if n := second(); n < 8 || n > 22 {
		t.Errorf("%d pictures in a second while saving, want about 20", n)
	}
	enc.mu.Lock()
	rates := slices.Clone(enc.rates)
	enc.mu.Unlock()
	if len(rates) == 0 || rates[len(rates)-1] > 3_000_000 {
		t.Errorf("the bit rates were %v while saving, want about a third of 8 Mbit/s", rates)
	}
	if err := s.SaveData(false); err != nil {
		t.Fatal(err)
	}
	if n := second(); n < 25 {
		t.Errorf("%d pictures in a second once no longer saving", n)
	}
}
