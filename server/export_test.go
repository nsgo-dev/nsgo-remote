package server

import (
	"time"

	"github.com/oneo-me/nsgo-remote/internal/adapt"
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
