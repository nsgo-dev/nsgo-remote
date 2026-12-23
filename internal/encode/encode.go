// Package encode adapts NSGo Media's low-latency video encoders to server.Encoders.
package encode

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/server"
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
	e := &Encoders{}
	e.codecs, e.names = order(caps)
	if len(e.codecs) == 0 {
		return nil, errors.New("encode: no supported video encoders found on this system")
	}
	return e, nil
}

// preference is the codecs best first at the same picture quality.
var preference = []string{codec.AV1, codec.HEVC, codec.H264}

// order lists the probed codecs as the server offers them: AV1 and HEVC
// where hardware encodes them, then H.264 on any backend, then the rest
// only software encodes, which a client takes only when forced to, since
// every client decodes H.264. Each codec's backends keep the probe's order
// with hardware first.
func order(caps []codec.Capability) ([]string, map[string][]string) {
	names := map[string][]string{}
	hardware := map[string]bool{}
	for _, hw := range []bool{true, false} {
		for _, c := range caps {
			if c.Hardware != hw || slices.Contains(names[c.Codec], c.Name) {
				continue
			}
			names[c.Codec] = append(names[c.Codec], c.Name)
			hardware[c.Codec] = hardware[c.Codec] || c.Hardware
		}
	}
	var codecs, soft []string
	for _, c := range preference {
		switch {
		case names[c] == nil:
		case c == codec.H264 || hardware[c]:
			codecs = append(codecs, c)
		default:
			soft = append(soft, c)
		}
	}
	return append(codecs, soft...), names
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
		cfg := codec.EncoderConfig{
			Codec:   codecName,
			Name:    name,
			Width:   width,
			Height:  height,
			FPS:     60,
			BitRate: defaultBitRate(width, height),
		}
		enc, err := codec.NewEncoder(cfg)
		if err == nil {
			return &encoder{enc: enc, cfg: cfg, reopen: strings.HasSuffix(name, "_videotoolbox")}, nil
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
	enc *codec.Encoder
	// cfg is what enc opened with, its bit rate the most SetBitRate sets.
	cfg codec.EncoderConfig
	// reopen says the backend reads its bit rate only as it opens, as
	// VideoToolbox does (nsgo-dev/nsgo-media#103), so a new rate waits in
	// rate for the next frame to reopen it.
	reopen     bool
	rate       int
	pendingKey bool
}

var _ server.BitRateEncoder = (*encoder)(nil)

func (e *encoder) MaxBitRate() int { return e.cfg.BitRate }

// SetBitRate changes the target bit rate; backends that apply it by
// reopening send a keyframe next.
func (e *encoder) SetBitRate(bps int) error {
	if bps <= 0 {
		return fmt.Errorf("encode: bit rate %d must be positive", bps)
	}
	if e.reopen {
		e.rate = bps
		return nil
	}
	if err := e.enc.SetBitRate(bps); err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	return nil
}

// reopenAt opens the backend anew at the waiting rate, keeping the old one
// when it fails to.
func (e *encoder) reopenAt() {
	cfg := e.cfg
	cfg.BitRate, e.rate = e.rate, 0
	enc, err := codec.NewEncoder(cfg)
	if err != nil {
		return
	}
	e.enc.Close()
	e.enc = enc
}

// Encode encodes frame into a single access unit: Annex B for H.264 and
// HEVC, a temporal unit of OBUs for AV1. Keyframe requests
// are retained across empty outputs until an actual keyframe is emitted so
// recovery after dropped frames or client requests is never lost.
func (e *encoder) Encode(frame server.Frame, key bool) ([]byte, bool, error) {
	cf, ok := frame.(*capture.Frame)
	if !ok {
		return nil, false, fmt.Errorf("encode: unsupported frame type %T", frame)
	}
	defer cf.Done()

	if e.rate > 0 {
		e.reopenAt()
	}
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
