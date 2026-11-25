// Package encode adapts NSGo Media's low-latency video encoders to server.Encoders.
package encode

import (
	"errors"
	"fmt"

	"github.com/oneo-me/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/capture"
	"github.com/oneo-me/nsgo-remote/server"
)

// Encoders probes and opens low-latency encoders through NSGo Media's codec
// package.
type Encoders struct {
	codecs []string
}

// New probes the video encoders available on this machine and returns an
// Encoders that advertises them in preference order.
func New() (*Encoders, error) {
	caps, err := codec.Encoders()
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	var codecs []string
	seen := map[string]bool{}
	for _, c := range caps {
		if !seen[c.Codec] {
			seen[c.Codec] = true
			codecs = append(codecs, c.Codec)
		}
	}
	if len(codecs) == 0 {
		return nil, errors.New("encode: no supported video encoders found on this system")
	}
	return &Encoders{codecs: codecs}, nil
}

// Codecs returns the available codec names, best first.
func (e *Encoders) Codecs() []string {
	out := make([]string, len(e.codecs))
	copy(out, e.codecs)
	return out
}

// New opens a low-latency encoder for codecName at width × height pixels.
func (e *Encoders) New(codecName string, width, height int) (server.Encoder, error) {
	enc, err := codec.NewEncoder(codec.EncoderConfig{
		Codec:   codecName,
		Width:   width,
		Height:  height,
		FPS:     60,
		BitRate: defaultBitRate(width, height),
	})
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	return &encoder{enc: enc}, nil
}

func defaultBitRate(width, height int) int {
	pixels := width * height
	switch {
	case pixels >= 3840*2160:
		return 16_000_000
	case pixels >= 2560*1440:
		return 12_000_000
	default:
		return 8_000_000
	}
}

type encoder struct {
	enc        *codec.Encoder
	pendingKey bool
}

// Encode encodes frame into a single Annex B access unit. Keyframe requests
// are retained across empty outputs until an actual keyframe is emitted so
// recovery after dropped frames or client requests is never lost.
func (e *encoder) Encode(frame server.Frame, key bool) ([]byte, bool, error) {
	cf, ok := frame.(*capture.Frame)
	if !ok {
		return nil, false, fmt.Errorf("encode: unsupported frame type %T", frame)
	}
	defer cf.Done()

	wantKey := key || e.pendingKey
	au, err := e.enc.Encode(cf.Frame, wantKey)
	if err != nil {
		return nil, false, fmt.Errorf("encode: %w", err)
	}
	if len(au.Data) == 0 {
		if wantKey {
			e.pendingKey = true
		}
		return nil, false, nil
	}
	if au.Keyframe {
		e.pendingKey = false
	} else if wantKey {
		e.pendingKey = true
	}
	return au.Data, au.Keyframe, nil
}

func (e *encoder) Close() error {
	return e.enc.Close()
}
