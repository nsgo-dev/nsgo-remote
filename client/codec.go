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
// They offer AV1 and HEVC only where hardware decodes them, so a server
// with hardware encoders picks them only when both ends have hardware.
func MediaDecoders() Decoders { return codecDecoders{} }

func (codecDecoders) Codecs() []string {
	caps, err := codec.Decoders()
	if err != nil {
		return nil
	}
	return hardwareCodecs(caps)
}

// decodes reports whether this device decodes name at all, in software
// too, which a forced codec takes.
func (codecDecoders) decodes(name string) bool {
	caps, err := codec.Decoders()
	return err == nil && slices.ContainsFunc(caps, func(c codec.Capability) bool { return c.Codec == name })
}

// hardwareCodecs lists AV1 then HEVC where hardware decodes them, then
// H.264 in hardware or software.
func hardwareCodecs(caps []codec.Capability) []string {
	var names []string
	for _, name := range []string{codec.AV1, codec.HEVC, codec.H264} {
		if slices.ContainsFunc(caps, func(c codec.Capability) bool {
			return c.Codec == name && (c.Hardware || name == codec.H264)
		}) {
			names = append(names, name)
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

// DecodeNV12 decodes unit into NV12 planes for View's GPU picture.
func (d *codecDecoder) DecodeNV12(unit []byte) (*codec.Frame, error) {
	return d.dec.DecodeNV12(unit)
}

func (d *codecDecoder) Flush() { d.dec.Flush() }

func (d *codecDecoder) Close() error { return d.dec.Close() }
