package server

import "github.com/oneo-me/nsgo-remote/internal/adapt"

// SetAdapt tunes how sessions follow the link until the returned function
// restores it.
func SetAdapt(cfg adapt.Config) (restore func()) {
	old := adaptConfig
	adaptConfig = cfg
	return func() { adaptConfig = old }
}
