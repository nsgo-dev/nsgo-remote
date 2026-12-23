//go:build darwin && !ios

package host

import (
	"context"
	"math"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/audio"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// TestMacOSSound plays a sound on this Mac and hears it from a client
// through ScreenCaptureKit, Opus and the session, within a moment.
func TestMacOSSound(t *testing.T) {
	if os.Getenv(macOSTest) == "" {
		t.Skip("set " + macOSTest + "=1 to play and hear this Mac's sound")
	}
	if enc, err := server.NewOpusEncoder(); err != nil {
		t.Skipf("no Opus encoder; NSGO_MEDIA_FFMPEG names NSGo Media's FFmpeg: %v", err)
	} else {
		enc.Close()
	}
	src, err := audio.New()
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{Capturer: capturer{}, Encoders: encoders{}, Injector: injector{}, Display: noopDisplay{}, Audio: src})
	cli, stream := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, stream)
	s, err := client.Connect(cli, client.Config{Decoders: decoders{}, Presenter: presenter{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.HasAudio() {
		t.Fatal("the session has no sound")
	}
	// Pull as an output does, at the sound's pace, from the start; the
	// sound plays once the capture and the heartbeats have started.
	buf := make([]float32, 480*client.AudioChannels)
	began := time.Now()
	var start time.Time
	var play *exec.Cmd
	pulled := 0
	for time.Since(began) < 6*time.Second {
		if play == nil && time.Since(began) > 3*time.Second {
			start, play = time.Now(), exec.Command("afplay", "/System/Library/Sounds/Glass.aiff")
			if err := play.Start(); err != nil {
				t.Fatal(err)
			}
			defer play.Wait()
		}
		for due := int(time.Since(began).Seconds() * client.AudioSampleRate); pulled+480 <= due; pulled += 480 {
			s.RenderAudio(buf)
			for _, v := range buf {
				if math.Abs(float64(v)) > 0.002 && play != nil {
					t.Logf("heard the sound %v after it began playing", time.Since(start))
					return
				}
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("heard nothing")
}
