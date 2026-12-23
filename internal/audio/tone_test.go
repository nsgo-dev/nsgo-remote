package audio

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// writeTone writes a second of a quiet 440 Hz tone as a 16-bit stereo WAV
// file at 48 kHz into a temporary folder and returns its path.
func writeTone(t *testing.T) string {
	t.Helper()
	const frames = 48000
	b := []byte("RIFF")
	b = binary.LittleEndian.AppendUint32(b, 36+frames*4)
	b = append(b, "WAVEfmt "...)
	b = binary.LittleEndian.AppendUint32(b, 16)
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = binary.LittleEndian.AppendUint16(b, 2)
	b = binary.LittleEndian.AppendUint32(b, 48000)
	b = binary.LittleEndian.AppendUint32(b, 48000*4)
	b = binary.LittleEndian.AppendUint16(b, 4)
	b = binary.LittleEndian.AppendUint16(b, 16)
	b = append(b, "data"...)
	b = binary.LittleEndian.AppendUint32(b, frames*4)
	for i := range frames {
		v := uint16(int16(4000 * math.Sin(2*math.Pi*440*float64(i)/48000)))
		b = binary.LittleEndian.AppendUint16(b, v)
		b = binary.LittleEndian.AppendUint16(b, v)
	}
	path := filepath.Join(t.TempDir(), "tone.wav")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// hear reads c for two seconds while play plays the tone, and checks the
// sound comes timed as it comes, loud enough to be the tone.
func hear(t *testing.T, c server.AudioCapture, play func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go play()
	var frames int
	var peak float64
	for {
		pcm, at, err := c.Read(ctx)
		if err != nil {
			break
		}
		if d := time.Since(at); d < -time.Millisecond || d > 300*time.Millisecond {
			t.Errorf("a chunk captured %v ago", d)
		}
		frames += len(pcm) / server.AudioChannels
		for _, s := range pcm {
			peak = max(peak, math.Abs(float64(s)))
		}
	}
	t.Logf("%d frames, peak %.3f", frames, peak)
	if frames < server.AudioSampleRate/2 {
		t.Errorf("%d frames in two seconds of a tone", frames)
	}
	if peak < 0.002 {
		t.Errorf("heard no sound: a peak of %.4f", peak)
	}
}
