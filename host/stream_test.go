package host

import (
	"image"
	"image/color"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// The real machines' stream tests decode with NSGo Media's decoder and time
// the server's encoders.

type realDecoders struct{}

func (realDecoders) Codecs() []string { return []string{codec.H264} }

func (realDecoders) New(name string, _, _ int) (client.Decoder, error) {
	dec, err := codec.NewDecoder(codec.DecoderConfig{Codec: name})
	if err != nil {
		return nil, err
	}
	return &realDecoder{dec: dec}, nil
}

type realDecoder struct{ dec *codec.Decoder }

func (d *realDecoder) Decode(unit []byte) (image.Image, error) {
	img, err := d.dec.Decode(unit)
	if err != nil {
		d.dec.Flush()
		return nil, err
	}
	if img == nil {
		return nil, nil
	}
	return img, nil
}

func (d *realDecoder) Close() error { return d.dec.Close() }

type streamPresenter struct {
	mu      sync.Mutex
	frames  int
	lastW   int
	lastH   int
	shape   *client.CursorShape
	posSeen bool
	posX    int
	posY    int
	posVis  bool
	// sampled is the last picture's pixel at sample.
	sample  image.Point
	sampled color.RGBA
}

func (p *streamPresenter) Picture(img image.Image) {
	b := img.Bounds()
	p.mu.Lock()
	p.frames++
	p.lastW, p.lastH = b.Dx(), b.Dy()
	if p.sample.In(b) {
		p.sampled = color.RGBAModel.Convert(img.At(p.sample.X, p.sample.Y)).(color.RGBA)
	}
	p.mu.Unlock()
}

func (p *streamPresenter) CursorShape(sh client.CursorShape) {
	p.mu.Lock()
	cp := sh
	p.shape = &cp
	p.mu.Unlock()
}

func (p *streamPresenter) CursorPosition(x, y int, visible bool) {
	p.mu.Lock()
	p.posSeen = true
	p.posX, p.posY, p.posVis = x, y, visible
	p.mu.Unlock()
}

// timedEncoders wraps a server.Encoders to measure capture-to-send duration
// (from Frame.Time() to the encoded access unit being handed to the wire).
type timedEncoders struct {
	base      server.Encoders
	mu        sync.Mutex
	samples   []time.Duration
	waitSum   time.Duration
	encodeSum time.Duration
}

func (e *timedEncoders) Codecs() []string { return e.base.Codecs() }

func (e *timedEncoders) New(codecName string, w, h int) (server.Encoder, error) {
	enc, err := e.base.New(codecName, w, h)
	if err != nil {
		return nil, err
	}
	return &timedEncoder{parent: e, base: enc}, nil
}

type timedEncoder struct {
	parent *timedEncoders
	base   server.Encoder
}

func (e *timedEncoder) Encode(f server.Frame, key bool) ([]byte, bool, error) {
	capturedAt := f.Time()
	before := time.Now()
	unit, isKey, err := e.base.Encode(f, key)
	if err == nil && len(unit) > 0 {
		now := time.Now()
		d := now.Sub(capturedAt)
		e.parent.mu.Lock()
		e.parent.samples = append(e.parent.samples, d)
		e.parent.waitSum += before.Sub(capturedAt)
		e.parent.encodeSum += now.Sub(before)
		e.parent.mu.Unlock()
	}
	return unit, isKey, err
}

func (e *timedEncoder) Close() error { return e.base.Close() }
