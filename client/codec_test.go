package client_test

import (
	"context"
	"image"
	"image/color"
	"net"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// syntheticFrame is an uncompressed BGRA frame produced by the test server.
type syntheticFrame struct {
	w, h int
	pix  []byte
	at   time.Time
}

func (f *syntheticFrame) Size() (int, int) { return f.w, f.h }
func (f *syntheticFrame) Time() time.Time  { return f.at }

func solidBGRA(w, h int, c color.RGBA) *syntheticFrame {
	pix := make([]byte, w*h*4)
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+1], pix[i+2], pix[i+3] = c.B, c.G, c.R, 0xff
	}
	return &syntheticFrame{w: w, h: h, pix: pix, at: time.Now()}
}

type syntheticCapturer struct {
	frames chan *syntheticFrame
}

func (c *syntheticCapturer) Next(ctx context.Context) (server.Frame, error) {
	select {
	case f := <-c.frames:
		return f, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type mediaEncoders struct{}

func (mediaEncoders) Codecs() []string { return []string{codec.H264} }

func (mediaEncoders) New(name string, w, h int) (server.Encoder, error) {
	enc, err := codec.NewEncoder(codec.EncoderConfig{
		Codec:   name,
		Width:   w,
		Height:  h,
		FPS:     30,
		BitRate: 2_000_000,
	})
	if err != nil {
		return nil, err
	}
	return &mediaEncoder{enc: enc}, nil
}

type mediaEncoder struct {
	enc *codec.Encoder
}

func (e *mediaEncoder) Encode(f server.Frame, key bool) ([]byte, bool, error) {
	sf := f.(*syntheticFrame)
	au, err := e.enc.Encode(codec.Frame{
		Format: codec.BGRA,
		Width:  sf.w,
		Height: sf.h,
		Data:   sf.pix,
	}, key)
	if err != nil || len(au.Data) == 0 {
		return nil, false, err
	}
	return au.Data, au.Keyframe, nil
}

func (e *mediaEncoder) Close() error { return e.enc.Close() }

type testInjector struct {
	events chan string
}

func (i *testInjector) Key(usage uint16, down bool) {
	if down {
		i.events <- "key-down"
	} else {
		i.events <- "key-up"
	}
}
func (i *testInjector) Text(text string) { i.events <- "text:" + text }
func (i *testInjector) Pointer(x, y int, b server.Buttons) {
	if b&server.ButtonLeft != 0 {
		i.events <- "click"
	}
}
func (i *testInjector) Wheel(dx, dy int) { i.events <- "wheel" }

type noopDisplay struct{}

func (noopDisplay) Follow(int, int, float64) error { return nil }
func (noopDisplay) Restore() error                 { return nil }

// TestEndToEndCodecSessionAndView verifies a real H.264 encode/decode loop
// through NSGo Media's codec package, rendered in client.View with input
// delivered back to the synthetic server.
func TestEndToEndCodecSessionAndView(t *testing.T) {
	if caps, err := codec.Decoders(); err != nil || len(caps) == 0 {
		t.Skipf("FFmpeg codec libraries unavailable: %v", err)
	}
	if caps, err := codec.Encoders(); err != nil || len(caps) == 0 {
		t.Skipf("no H.264 encoder available: %v", err)
	}

	cap := &syntheticCapturer{frames: make(chan *syntheticFrame, 16)}
	inj := &testInjector{events: make(chan string, 32)}
	srv := server.New(server.Config{
		Capturer: cap,
		Encoders: mediaEncoders{},
		Injector: inj,
		Display:  noopDisplay{},
	})

	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, b) }()

	var presented color.RGBA
	gotFrame := make(chan color.RGBA, 16)
	pres := &samplePresenter{onFrame: func(c color.RGBA) {
		presented = c
		select {
		case gotFrame <- c:
		default:
		}
	}}

	// Decoders is nil: Connect uses MediaDecoders() (hardware-first H.264).
	s, err := client.Connect(a, client.Config{
		Presenter: pres,
		Width:     320,
		Height:    240,
		Scale:     1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Close()
		cancel()
		<-served
	})

	if s.Codec() != codec.H264 {
		t.Fatalf("negotiated codec %q, want %q", s.Codec(), codec.H264)
	}

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return client.View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{Width: core.Pt(320), Height: core.Pt(240)},
		}
	}, nsgotest.Size(320, 240), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

	// Stream a few green frames so the encoder/decoder pipeline flushes a picture.
	for range 5 {
		cap.frames <- solidBGRA(160, 120, color.RGBA{R: 20, G: 220, B: 30, A: 255})
	}
	select {
	case c := <-gotFrame:
		if c.G < 160 || c.R > 80 || c.B > 80 {
			t.Errorf("decoded center pixel = %+v, want green-dominant", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for decoded H.264 frame (last=%+v)", presented)
	}

	// Present the decoded frame in client.View. Where the test has a GPU, the
	// view leaves it first, since a Presenter's pictures are not planes.
	app.WaitUntil(5*time.Second, func() bool {
		app.Advance(16 * time.Millisecond)
		return app.FindMounted("id:remote-gpu") == nil
	})
	app.Advance(16 * time.Millisecond)

	// Send pointer click, key press, and wheel through client.View and verify arrival.
	app.MouseDownAt("id:remote", core.Point{X: 160, Y: 120}, core.MouseButtonLeft)
	app.KeyCodeDown("KeyA")
	app.KeyCodeUp("KeyA")
	app.Wheel("id:remote", core.Point{X: 0, Y: -100}, core.Modifiers{})

	for _, want := range []string{"click", "key-down", "key-up", "wheel"} {
		select {
		case got := <-inj.events:
			if got != want {
				t.Errorf("injected %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %q", want)
		}
	}
}

type samplePresenter struct {
	onFrame func(color.RGBA)
}

func (p *samplePresenter) Picture(img image.Image) {
	b := img.Bounds()
	c := color.RGBAModel.Convert(img.At(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2)).(color.RGBA)
	p.onFrame(c)
}

func (*samplePresenter) CursorShape(client.CursorShape) {}
func (*samplePresenter) CursorPosition(int, int, bool)  {}
