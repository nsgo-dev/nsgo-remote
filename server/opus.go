//go:build !android || cgo

package server

import (
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
)

// audioBitRate is the Opus encoder's bit rate: enough for music in libopus'
// low-delay mode, and little beside the picture.
const audioBitRate = 128000

// NewOpusEncoder opens NSGo Media's Opus encoder for the sound, which
// sessions use unless Config.AudioEncoder says otherwise.
func NewOpusEncoder() (AudioEncoder, error) {
	e, err := codec.NewAudioEncoder(codec.AudioEncoderConfig{
		Codec: codec.Opus, SampleRate: AudioSampleRate, Channels: AudioChannels,
		BitRate: audioBitRate, FrameDuration: 10 * time.Millisecond,
	})
	if err != nil {
		return nil, err
	}
	return opusEncoder{e}, nil
}

type opusEncoder struct{ e *codec.AudioEncoder }

func (o opusEncoder) Encode(frame []float32) ([]byte, error) {
	pkts, err := o.e.Encode(frame)
	if err != nil || len(pkts) == 0 {
		return nil, err
	}
	return pkts[0].Data, nil
}

func (o opusEncoder) Close() error { return o.e.Close() }
