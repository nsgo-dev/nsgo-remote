package client

import (
	"image"
	"slices"

	"github.com/nsgo-dev/nsgo-media/codec"
)

// codecDecoders adapts NSGo Media's codec package to Decoders.
type codecDecoders struct{}

// MediaDecoders returns Decoders backed by NSGo Media's codec package,
// preferring hardware decoding and falling back to software on failure.
func MediaDecoders() Decoders { return codecDecoders{} }

func (codecDecoders) Codecs() []string {
	caps, err := codec.Decoders()
	if err != nil {
		return nil
	}
	var names []string
	for _, c := range caps {
		if !slices.Contains(names, c.Codec) {
			names = append(names, c.Codec)
		}
	}
	return names
}

func (codecDecoders) New(name string, _, _ int) (Decoder, error) {
	dec, err := codec.NewDecoder(codec.DecoderConfig{Codec: name})
	if err != nil {
		return nil, err
	}
	return &codecDecoder{dec: dec}, nil
}

type codecDecoder struct {
	dec *codec.Decoder
}

func (d *codecDecoder) Decode(unit []byte) (image.Image, error) {
	img, err := d.dec.Decode(unit)
	if err != nil || img == nil {
		return nil, err
	}
	return img, nil
}

func (d *codecDecoder) Flush() { d.dec.Flush() }

func (d *codecDecoder) Close() error { return d.dec.Close() }
