package client

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func TestStatsTrackerWindows(t *testing.T) {
	now := time.Unix(100, 0)
	tr := statsTracker{now: func() time.Time { return now }}
	if st := tr.snapshot(); st != (Stats{}) {
		t.Fatalf("before any unit: %+v", st)
	}
	// 20 pictures of 12.5 kB in half a second, then the window ends at 1 s.
	for i := range 20 {
		tr.unit(12500)
		tr.picture(time.Duration(10+i)*time.Millisecond, true)
		now = now.Add(25 * time.Millisecond)
	}
	tr.drop()
	tr.unit(500) // dropped while waiting for a keyframe
	if st := tr.snapshot(); st.FPS != 0 || st.Dropped != 1 {
		t.Fatalf("mid window: %+v, want no rates yet and 1 dropped", st)
	}
	now = now.Add(500 * time.Millisecond)
	st := tr.snapshot()
	if st.FPS != 20 {
		t.Errorf("FPS = %v, want 20", st.FPS)
	}
	if want := float64((20*12500 + 500) * 8); st.BitRate != want {
		t.Errorf("BitRate = %v, want %v", st.BitRate, want)
	}
	// The median of 10..29 ms, the lower middle as TestLatency's.
	if st.Latency != 19*time.Millisecond {
		t.Errorf("Latency = %v, want 19ms", st.Latency)
	}
	if st.Dropped != 1 {
		t.Errorf("Dropped = %d, want 1", st.Dropped)
	}

	// A picture without a peer clock counts toward the rate only.
	tr.unit(1000)
	tr.picture(0, false)
	now = now.Add(2 * time.Second)
	st = tr.snapshot()
	if st.FPS != 0.5 || st.BitRate != 4000 || st.Latency != 0 {
		t.Errorf("after a 2 s window of one unmeasured picture: %+v", st)
	}
	// An idle window reads zero, while drops add up for the session.
	now = now.Add(time.Second)
	tr.drop()
	if st = tr.snapshot(); st.FPS != 0 || st.BitRate != 0 || st.Dropped != 2 {
		t.Errorf("idle window: %+v", st)
	}
}

func TestStatsFormatting(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{formatMillis(0), "–"},
		{formatMillis(11800 * time.Microsecond), "11.8 ms"},
		{formatBitRate(0), "0 kbps"},
		{formatBitRate(640e3), "640 kbps"},
		{formatBitRate(12.34e6), "12.3 Mbps"},
		{CodecName("h264"), "H.264"},
		{CodecName("hevc"), "HEVC"},
		{CodecName("av1"), "AV1"},
		{CodecName(""), "–"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

// TestSessionStats streams units whose capture times are 30 ms before they
// are sent and checks what the session measures of them.
func TestSessionStats(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})
	if st := s.Stats(); st.Codec != "h264" || st.Dropped != 0 {
		t.Fatalf("at start: %+v", st)
	}

	// A unit before any keyframe, then one that fails to decode, drop.
	peer.conn.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Data: []byte{1}})
	waitFor(t, func() bool { return s.Stats().Dropped == 1 })
	dec.failNext.Store(true)
	peer.conn.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Key: true, Data: []byte{1}})
	waitFor(t, func() bool { return s.Stats().Dropped == 2 })

	// Latency needs a round trip, which the first heartbeats give.
	waitFor(t, func() bool { return s.Stats().RTT > 0 })
	const ago = 30 * time.Millisecond
	data := make([]byte, 1000)
	end := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(end) {
		peer.conn.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Key: true, Time: peer.conn.Clock(time.Now().Add(-ago)), Data: data})
		time.Sleep(20 * time.Millisecond)
	}
	st := s.Stats()
	if st.FPS < 10 || st.FPS > 60 {
		t.Errorf("FPS = %v, want about 50", st.FPS)
	}
	if st.BitRate < 8000*10 {
		t.Errorf("BitRate = %v, want about 400 kbps", st.BitRate)
	}
	// The peer clock is off by at most half the round trip, tiny on a pipe.
	if st.Latency < ago-5*time.Millisecond || st.Latency > ago+200*time.Millisecond {
		t.Errorf("Latency = %v, want about %v", st.Latency, ago)
	}
	if st.Dropped != 2 {
		t.Errorf("Dropped = %d, want 2", st.Dropped)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestViewLeavesShortcuts checks a shortcut reaches the app's binding
// without its key reaching the server, while other keys still do.
func TestViewLeavesShortcuts(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})
	pressed := 0
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		cx.OnKey("ctrl+alt+shift+s", func() { pressed++ })
		return View{
			Session:   s,
			Shortcuts: []string{"ctrl+alt+shift+s"},
			TestID:    "remote",
			Style:     core.Style{Width: core.Pt(400), Height: core.Pt(200)},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
	app.Focus("id:remote")

	app.Key("ctrl+alt+shift+s")
	if pressed != 1 {
		t.Fatalf("the binding ran %d times, want 1", pressed)
	}
	app.Key("a")
	for {
		k := nextMsg[*wire.Key](t, peer.received)
		if k.Usage == 0x16 {
			t.Fatalf("the shortcut's S reached the server: %+v", k)
		}
		if k.Usage == 0x04 {
			break
		}
	}
}

// TestSessionViewShowsStats toggles the statistics overlay of a session
// streaming pictures.
func TestSessionViewShowsStats(t *testing.T) {
	var show *core.Signal[bool]
	peers := make(chan *wire.Conn, 1)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		show = core.NewSignal(cx, false)
		return SessionView{
			Dial: func(context.Context) (io.ReadWriteCloser, error) {
				c, srv := net.Pipe()
				go func() {
					conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
					if err != nil {
						return
					}
					peers <- conn
					for {
						if _, err := conn.Receive(); err != nil {
							return
						}
					}
				}()
				return c, nil
			},
			Decoders:  &fakeDecoders{codecs: []string{"h264"}},
			ShowStats: show.Get,
			Labels:    SessionLabels{Codec: "编码"},
		}
	}, nsgotest.Size(400, 300), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
	app.WaitFor("id:session", 5*time.Second)
	peer := <-peers
	defer peer.Close("test done")
	if app.Exists("id:stats") {
		t.Fatal("the overlay shows before it is asked for")
	}
	app.Post(func() { show.Set(true) })
	app.WaitFor("id:stats", 5*time.Second)
	app.Find("text:编码")
	app.Find("text:Round trip")
	if got := app.Find("id:stats-codec").Text; got != "H.264" {
		t.Errorf("codec shows %q", got)
	}
	peer.SendPicture(&wire.AccessUnit{Width: 64, Height: 64, Data: []byte{1}})
	app.WaitUntil(5*time.Second, func() bool { return app.Find("id:stats-dropped").Text == "1" })
	app.Post(func() { show.Set(false) })
	app.WaitForGone("id:stats", 5*time.Second)
}

// TestShortcutLayouts checks shortcuts match by the letter the layout types,
// and by the US keyboard's where that is of another script.
func TestShortcutLayouts(t *testing.T) {
	mods := core.Modifiers{Control: true, Alt: true, Shift: true}
	for _, tt := range []struct {
		name, shortcut, key, code string
		mods                      core.Modifiers
		want                      bool
	}{
		{"US", "ctrl+alt+shift+s", "s", "KeyS", mods, true},
		{"no position", "ctrl+alt+shift+s", "s", "", mods, true},
		{"Dvorak's S", "ctrl+alt+shift+s", "s", "Semicolon", mods, true},
		{"Dvorak's O at S", "ctrl+alt+shift+s", "o", "KeyS", mods, false},
		{"Russian at S", "ctrl+alt+shift+s", "ы", "KeyS", mods, true},
		{"Hebrew at S", "ctrl+alt+shift+s", "ד", "KeyS", mods, true},
		{"Russian elsewhere", "ctrl+alt+shift+s", "в", "KeyD", mods, false},
		{"Russian with other modifiers", "ctrl+alt+shift+s", "ы", "KeyS", core.Modifiers{Control: true}, false},
		{"Russian at a bracket", "ctrl+[", "х", "BracketLeft", core.Modifiers{Control: true}, true},
		{"accented Latin at S", "ctrl+alt+shift+s", "ß", "KeyS", mods, false},
		{"modifier alone", "ctrl+alt+shift+s", "shift", "ShiftLeft", mods, false},
	} {
		e := core.KeyEvent{Key: tt.key, Code: tt.code, Modifiers: tt.mods}
		if got := isShortcut(e, []string{tt.shortcut}, false); got != tt.want {
			t.Errorf("%s: isShortcut(%q at %s, %s) = %v", tt.name, tt.key, tt.code, tt.shortcut, got)
		}
	}
}
