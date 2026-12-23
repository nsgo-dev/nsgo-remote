package client

import (
	"fmt"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// drawSize reads NSGO_REMOTE_DRAW_SIZE, 3840x2160 when unset.
func drawSize(t *testing.T) (int, int) {
	w, h := 3840, 2160
	if s := os.Getenv("NSGO_REMOTE_DRAW_SIZE"); s != "" {
		if _, err := fmt.Sscanf(s, "%dx%d", &w, &h); err != nil {
			t.Fatalf("NSGO_REMOTE_DRAW_SIZE %q: %v", s, err)
		}
	}
	return w, h
}

// TestDrawServe serves a picture of NSGO_REMOTE_DRAW_SIZE changing at 60
// fps at the address NSGO_REMOTE_DRAW_SERVE names, for TestDrawCost in
// another process, until it is stopped. It sends a two-second loop NSGo
// Media encoded beforehand, so its pictures come at 60 fps whatever the
// encoder's speed, each stamped as captured when sent.
func TestDrawServe(t *testing.T) {
	address := os.Getenv("NSGO_REMOTE_DRAW_SERVE")
	if address == "" {
		t.Skip("set NSGO_REMOTE_DRAW_SERVE to an address to serve a changing picture on")
	}
	w, h := drawSize(t)
	units, err := encodeLoop(w, h, 120)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("serving %dx%d at 60 fps on %s", w, h, l.Addr())
	for {
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if err := serveLoop(c, w, h, units); err != nil {
			t.Log(err)
		}
	}
}

// encodeLoop encodes n pictures of a gradient with colored chroma, a bar
// sweeping across it and a band of rows changing as a terminal's text does,
// the first a keyframe.
func encodeLoop(w, h, n int) ([][]byte, error) {
	enc, err := codec.NewEncoder(codec.EncoderConfig{Codec: codec.H264, Width: w, Height: h, FPS: 60, BitRate: 16_000_000})
	if err != nil {
		return nil, err
	}
	defer enc.Close()
	frame := codec.Frame{Format: codec.NV12, Width: w, Height: h, Data: make([]byte, w*h), Stride: w, UV: make([]byte, w*h/2), UVStride: w}
	for y := range h {
		for x := range w {
			frame.Data[y*w+x] = byte(16 + 200*x/w)
		}
	}
	for i := range frame.UV {
		frame.UV[i] = byte(64 + i%128)
	}
	var units [][]byte
	for i := 0; len(units) < n; i++ {
		bar := i * 16 % (w - 64)
		for y := range h {
			for x := bar; x < bar+64; x++ {
				frame.Data[y*w+x] = byte(235 - i%64)
			}
		}
		band := (i * 24) % (h - 24)
		for y := band; y < band+24; y++ {
			for x := 0; x < w; x += 7 {
				frame.Data[y*w+x] = byte(16 + (x*i+y)%220)
			}
		}
		au, err := enc.Encode(frame, i == 0)
		if err != nil {
			return nil, err
		}
		if len(au.Data) > 0 && (len(units) > 0 || au.Keyframe) {
			units = append(units, au.Data)
		}
	}
	return units, nil
}

// serveLoop sends units over and over at 60 fps, from the keyframe again
// when the client asks for one.
func serveLoop(c net.Conn, w, h int, units [][]byte) error {
	conn, _, err := wire.Open(c, wire.Hello{Codecs: []string{codec.H264}}, wire.DefaultHeartbeats)
	if err != nil {
		return err
	}
	defer conn.Close("done")
	var key atomic.Bool
	go func() {
		for {
			m, err := conn.Receive()
			if err != nil {
				return
			}
			if _, ok := m.(*wire.KeyframeRequest); ok {
				key.Store(true)
			}
		}
	}()
	ticker := time.NewTicker(time.Second / 60)
	defer ticker.Stop()
	for i := 0; ; i = (i + 1) % len(units) {
		select {
		case <-conn.Done():
			return conn.Err()
		case <-ticker.C:
		}
		if key.Swap(false) {
			i = 0
		}
		conn.SendPicture(&wire.AccessUnit{Width: uint32(w), Height: uint32(h), Time: conn.Clock(time.Now()), Key: i == 0, Data: units[i]})
	}
}

// TestDrawCost draws the picture of the server at NSGO_REMOTE_DRAW, as
// TestDrawServe serves it, for NSGO_REMOTE_DRAW_TIME, 20s when unset, first
// on the GPU and then through core.Image, and reports this process's CPU
// use and each picture's latency from its sending to its handing to the
// platform to draw, on the server's clock. Run it with
// nsgo test -target, passing both and NSGO_MEDIA_FFMPEG with -env; the
// window draws the picture at 2560x1440 pixels.
func TestDrawCost(t *testing.T) {
	address := os.Getenv("NSGO_REMOTE_DRAW")
	if address == "" {
		t.Skip("set NSGO_REMOTE_DRAW to a TestDrawServe server's address")
	}
	span := 20 * time.Second
	if s := os.Getenv("NSGO_REMOTE_DRAW_TIME"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		span = d
	}
	for _, mode := range []string{"GPU", "Image"} {
		t.Run(mode, func(t *testing.T) {
			noGPU = mode == "Image"
			defer func() { noGPU = false }()
			measureDrawing(t, address, span)
		})
	}
}

func measureDrawing(t *testing.T, address string, span time.Duration) {
	c, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Connect(c, Config{Width: 2560, Height: 1440, Scale: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var (
		mu        sync.Mutex
		measuring bool
		latencies []time.Duration
	)
	drawnHook = func(s *Session) {
		now, ok := s.conn.PeerClock()
		mu.Lock()
		defer mu.Unlock()
		if measuring && ok {
			latencies = append(latencies, time.Duration(now-s.frames.pictureAt.Load()))
		}
	}
	defer func() { drawnHook = nil }()
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return View{Session: s, TestID: "remote", Style: core.Style{Width: core.Pt(1280), Height: core.Pt(720)}}
	}, nsgotest.Size(1280, 720), nsgotest.Measure())

	// Settle for two seconds before measuring.
	app.Advance(2 * time.Second)
	before := processCPU()
	start := time.Now()
	mu.Lock()
	measuring = true
	mu.Unlock()
	app.Advance(span)
	mu.Lock()
	measuring = false
	got := slices.Clone(latencies)
	mu.Unlock()
	cpu := processCPU() - before
	wall := time.Since(start)
	if len(got) == 0 {
		t.Fatalf("no pictures drawn: %v, %+v", s.Err(), s.Stats())
	}

	slices.Sort(got)
	at := func(q float64) time.Duration { return got[int(q*float64(len(got)-1))].Round(100 * time.Microsecond) }
	st := s.Stats()
	t.Logf("%s: %s, %d pictures drawn at %.1f fps, decoded at %.1f fps, %d dropped", t.Name(), s.Codec(), len(got), float64(len(got))/wall.Seconds(), st.FPS, st.Dropped)
	t.Logf("CPU %.0f%% of a core; sent to drawing: median %v, p95 %v; sent to decoded: median %v",
		100*cpu.Seconds()/wall.Seconds(), at(0.5), at(0.95), st.Latency.Round(100*time.Microsecond))
}
