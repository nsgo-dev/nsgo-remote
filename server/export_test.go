package server

import (
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/adapt"
)

// SetAdapt tunes how sessions follow the link until the returned function
// restores it.
func SetAdapt(cfg adapt.Config) (restore func()) {
	old := adaptConfig
	adaptConfig = cfg
	return func() { adaptConfig = old }
}

// SetDisplayPoll sets how often sessions list the displays until the
// returned function restores it.
func SetDisplayPoll(d time.Duration) (restore func()) {
	old := displayPoll.Swap(int64(d))
	return func() { displayPoll.Store(old) }
}

// SetAudioRetry sets how long sessions wait to capture the sound again
// until the returned function restores it.
func SetAudioRetry(d time.Duration) (restore func()) {
	old := audioRetry.Swap(int64(d))
	return func() { audioRetry.Store(old) }
}

// FrameAudio cuts chunks captured at their times into frames as sessions
// do, returning each frame's first sample and time.
func FrameAudio(chunks [][]float32, at []time.Time) (first []float32, times []time.Time) {
	var f audioFramer
	for i, c := range chunks {
		f.add(c, at[i], func(frame []float32, at time.Time) {
			first = append(first, frame[0])
			times = append(times, at)
		})
	}
	return first, times
}
