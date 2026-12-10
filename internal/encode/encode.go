// Package encode adapts NSGo Media's low-latency video encoders to server.Encoders.
package encode

import (
	"errors"
	"fmt"
	"slices"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/capture"
	"github.com/oneo-me/nsgo-remote/server"
)

// Encoders probes and opens low-latency encoders through NSGo Media's codec
// package.
type Encoders struct {
	codecs []string
	// names are each codec's backends that opened in the probe, best first,
	// such as h264_nvenc, h264_qsv, h264_amf and h264_mf on Windows.
	names map[string][]string
}

// New probes the video encoders available on this machine and returns an
// Encoders that advertises them in preference order.
func New() (*Encoders, error) {
	caps, err := codec.Encoders()
	if err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	e := &Encoders{names: map[string][]string{}}
	for _, c := range caps {
		names := e.names[c.Codec]
		if names == nil {
			e.codecs = append(e.codecs, c.Codec)
		}
		if !slices.Contains(names, c.Name) {
			e.names[c.Codec] = append(names, c.Name)
		}
	}
	if len(e.codecs) == 0 {
		return nil, errors.New("encode: no supported video encoders found on this system")
	}
	return e, nil
}

// Codecs returns the available codec names, best first.
func (e *Encoders) Codecs() []string {
	out := make([]string, len(e.codecs))
	copy(out, e.codecs)
	return out
}

// New opens a low-latency encoder for codecName at width × height pixels,
// on the first backend of the probe's that opens at that size.
func (e *Encoders) New(codecName string, width, height int) (server.Encoder, error) {
	var errs []error
	for _, name := range e.names[codecName] {
		enc, err := codec.NewEncoder(codec.EncoderConfig{
			Codec:   codecName,
			Name:    name,
			Width:   width,
			Height:  height,
			FPS:     60,
			BitRate: defaultBitRate(width, height),
		})
		if err == nil {
			return &encoder{enc: enc}, nil
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return nil, fmt.Errorf("encode: no %s encoder", codecName)
	}
	return nil, fmt.Errorf("encode: %w", errors.Join(errs...))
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
