package client

import (
	"fmt"
	"image"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

// statsWindow is how long the rates and the latency of Stats span.
const statsWindow = time.Second

// statsRefresh is how often the statistics overlay reads the session's.
const statsRefresh = 500 * time.Millisecond

// Stats are a session's measurements: the rates and the latency over its
// last second, the rest since it began.
type Stats struct {
	// Codec is the codec the picture comes in, by FFmpeg's name.
	Codec string
	// RTT is the last measured round trip, zero before the first.
	RTT time.Duration
	// Latency is the median time from each picture's capture on the server
	// to its decoded copy here, ready to draw, on the server's clock as the
	// heartbeats estimate it; zero when no picture was measured.
	Latency time.Duration
	// FPS is the pictures decoded per second.
	FPS float64
	// BitRate is the bits per second of the access units received.
	BitRate float64
	// Dropped counts the access units received that could not be shown:
	// those waiting for a keyframe and those that failed to decode.
	Dropped uint64
}

// Picture returns a copy of the newest picture, also after the session ended,
// so that an app can show it while it connects again; nil before the first.
// A session with a Presenter hands each picture to that instead, and keeps
// the newest here too. Call it now and then, not for every picture: it
// copies the whole one.
func (s *Session) Picture() *image.RGBA { return s.frames.newest() }

// Stats returns the session's measurements now.
func (s *Session) Stats() Stats {
	st := s.stats.snapshot()
	st.Codec = s.codec
	st.RTT = s.conn.RTT()
	return st
}

// statsTracker counts what the receive worker sees in windows of
// statsWindow and keeps the last full window's results.
type statsTracker struct {
	mu  sync.Mutex
	now func() time.Time

	start     time.Time
	bytes     int64
	pictures  int
	latencies []time.Duration

	fps, bitRate float64
	latency      time.Duration
	dropped      uint64
}

func (t *statsTracker) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// roll ends the window once it spans statsWindow at now; the lock is held.
func (t *statsTracker) roll(now time.Time) {
	if t.start.IsZero() {
		t.start = now
		return
	}
	elapsed := now.Sub(t.start)
	if elapsed < statsWindow {
		return
	}
	secs := elapsed.Seconds()
	t.fps = float64(t.pictures) / secs
	t.bitRate = float64(t.bytes*8) / secs
	t.latency = 0
	if n := len(t.latencies); n > 0 {
		slices.Sort(t.latencies)
		t.latency = t.latencies[(n-1)/2]
	}
	t.start, t.bytes, t.pictures, t.latencies = now, 0, 0, t.latencies[:0]
}

// unit counts an access unit of n bytes received.
func (t *statsTracker) unit(n int) {
	t.mu.Lock()
	t.roll(t.clock())
	t.bytes += int64(n)
	t.mu.Unlock()
}

// picture counts a decoded picture, and its latency when measured.
func (t *statsTracker) picture(latency time.Duration, measured bool) {
	t.mu.Lock()
	t.roll(t.clock())
	t.pictures++
	if measured {
		t.latencies = append(t.latencies, latency)
	}
	t.mu.Unlock()
}

// drop counts an access unit that could not be shown.
func (t *statsTracker) drop() {
	t.mu.Lock()
	t.dropped++
	t.mu.Unlock()
}

func (t *statsTracker) snapshot() Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.roll(t.clock())
	return Stats{Latency: t.latency, FPS: t.fps, BitRate: t.bitRate, Dropped: t.dropped}
}

// statsOverlay shows s's Stats in the top left corner, letting the pointer
// through to the picture.
func statsOverlay(cx *core.Scope, s *Session, labels SessionLabels) core.Node {
	stats := core.NewSignal(cx, s.Stats())
	var stop func() bool
	var tick func()
	tick = func() {
		stats.Set(s.Stats())
		stop = cx.AfterFunc(statsRefresh, tick)
	}
	stop = cx.AfterFunc(statsRefresh, tick)
	cx.Cleanup(func() { stop() })

	white := core.RGB(0xffffff)
	row := func(id, label string, value func(Stats) string) core.Node {
		return core.View{
			Style: core.Style{Direction: core.Row, Gap: 12, JustifyContent: core.JustifySpaceBetween},
			Children: []core.Node{
				core.Text{Content: label, Style: core.Style{FontSize: 12, Color: core.RGBA(0xffffff, 0.7)}},
				core.Text{
					ContentFunc: func() string { return value(stats.Get()) },
					TestID:      "stats-" + id,
					Style:       core.Style{FontSize: 12, FontWeight: 600, Color: white, FontFeatures: map[string]int{"tnum": 1}},
				},
			},
		}
	}
	return core.View{
		TestID: "stats",
		Style: core.Style{
			Position:      core.Absolute,
			Top:           core.Pt(8),
			Left:          core.Pt(8),
			Width:         core.Pt(200),
			Gap:           2,
			Padding:       core.Symmetric(6, 10),
			CornerRadius:  6,
			Background:    core.RGBA(0x000000, 0.6),
			PointerEvents: core.PointerEventsNone,
		},
		Children: []core.Node{
			row("rtt", labels.RoundTrip, func(st Stats) string { return formatMillis(st.RTT) }),
			row("latency", labels.Latency, func(st Stats) string { return formatMillis(st.Latency) }),
			row("fps", labels.FrameRate, func(st Stats) string { return fmt.Sprintf("%.0f fps", st.FPS) }),
			row("bitrate", labels.BitRate, func(st Stats) string { return formatBitRate(st.BitRate) }),
			row("codec", labels.Codec, func(st Stats) string { return CodecName(st.Codec) }),
			row("dropped", labels.Dropped, func(st Stats) string { return strconv.FormatUint(st.Dropped, 10) }),
		},
	}
}

// formatMillis writes d in milliseconds, or a dash for none measured.
func formatMillis(d time.Duration) string {
	if d <= 0 {
		return "–"
	}
	return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
}

// formatBitRate writes bits per second in Mbps, or kbps below one.
func formatBitRate(bps float64) string {
	if bps >= 1e6 {
		return fmt.Sprintf("%.1f Mbps", bps/1e6)
	}
	return fmt.Sprintf("%.0f kbps", bps/1e3)
}

// CodecName writes an FFmpeg codec name as people know it, such as HEVC
// for hevc.
func CodecName(codec string) string {
	switch codec {
	case "h264":
		return "H.264"
	case "hevc", "h265":
		return "HEVC"
	case "":
		return "–"
	default:
		return strings.ToUpper(codec)
	}
}
