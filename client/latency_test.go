package client

import (
	"fmt"
	"image"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// TestLatency connects to the server at the address NSGO_REMOTE_LATENCY
// names with a view of NSGO_REMOTE_LATENCY_SIZE, 1280x800 when unset, and
// measures how long each picture takes from its capture on the server to
// being decoded and copied for drawing here, on the server's clock as the
// heartbeats estimate it, for NSGO_REMOTE_LATENCY_TIME, 30s when unset.
// Only screens that change send pictures, so keep something moving there.
func TestLatency(t *testing.T) {
	address := os.Getenv("NSGO_REMOTE_LATENCY")
	if address == "" {
		t.Skip("set NSGO_REMOTE_LATENCY to a server's address to measure its latency")
	}
	width, height := 1280, 800
	if s := os.Getenv("NSGO_REMOTE_LATENCY_SIZE"); s != "" {
		if _, err := fmt.Sscanf(s, "%dx%d", &width, &height); err != nil {
			t.Fatalf("NSGO_REMOTE_LATENCY_SIZE %q: %v", s, err)
		}
	}
	span := 30 * time.Second
	if s := os.Getenv("NSGO_REMOTE_LATENCY_TIME"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		span = d
	}
	stream, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	decoders := MediaDecoders()
	conn, remote, err := wire.Open(stream, wire.Hello{
		Codecs: decoders.Codecs(),
		View:   wire.View{Width: uint32(width), Height: uint32(height), Scale: 1},
	}, wire.DefaultHeartbeats)
	if err != nil {
		t.Fatal(err)
	}
	codec, ok := wire.ChooseCodec(remote.Codecs, decoders.Codecs())
	if !ok {
		conn.Close("no codec")
		t.Fatalf("no codec in common: server %v, client %v", remote.Codecs, decoders.Codecs())
	}
	time.AfterFunc(span, func() { conn.Close("measured") })

	var (
		dec       Decoder
		size      image.Point
		dst       *image.RGBA
		latencies []time.Duration
		frames    int
		first     time.Time
		needKey   = true
	)
	defer func() {
		if dec != nil {
			dec.Close()
		}
	}()
	for {
		m, err := conn.Receive()
		if err != nil {
			break
		}
		unit, ok := m.(*wire.AccessUnit)
		if !ok {
			continue
		}
		if p := (image.Point{int(unit.Width), int(unit.Height)}); dec == nil || p != size {
			if dec != nil {
				dec.Close()
			}
			if dec, err = decoders.New(codec, p.X, p.Y); err != nil {
				conn.Close(err.Error())
				t.Fatal(err)
			}
			size, needKey, dst = p, true, image.NewRGBA(image.Rectangle{Max: p})
		}
		if needKey && !unit.Key {
			conn.Send(&wire.KeyframeRequest{})
			continue
		}
		picture, err := dec.Decode(unit.Data)
		if err != nil {
			needKey = true
			conn.Send(&wire.KeyframeRequest{})
			continue
		}
		needKey = false
		if picture == nil {
			continue
		}
		copyToRGBA(dst, picture)
		now, ok := conn.PeerClock()
		if !ok {
			continue
		}
		if frames == 0 {
			first = time.Now()
		}
		frames++
		latencies = append(latencies, time.Duration(now-unit.Time))
	}
	if len(latencies) == 0 {
		t.Fatalf("no pictures measured: %v", conn.Err())
	}
	slices.Sort(latencies)
	var sum time.Duration
	for _, l := range latencies {
		sum += l
	}
	at := func(q float64) time.Duration { return latencies[int(q*float64(len(latencies)-1))] }
	fps := float64(frames) / time.Since(first).Seconds()
	t.Logf("%s %dx%d, %d pictures at %.1f fps, round trip %v", codec, size.X, size.Y, frames, fps, conn.RTT().Round(100*time.Microsecond))
	t.Logf("capture to drawn: median %v, mean %v, p95 %v, min %v, max %v",
		at(0.5).Round(100*time.Microsecond), (sum / time.Duration(len(latencies))).Round(100*time.Microsecond),
		at(0.95).Round(100*time.Microsecond), latencies[0].Round(100*time.Microsecond), latencies[len(latencies)-1].Round(100*time.Microsecond))
}
