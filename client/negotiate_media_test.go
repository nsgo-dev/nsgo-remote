package client_test

import (
	"context"
	"errors"
	"image/color"
	"net"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/encode"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// nv12Capturer captures solid green NV12 frames, as the server's capture
// backends deliver.
type nv12Capturer struct{ w, h int }

func (c nv12Capturer) Next(ctx context.Context) (server.Frame, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(16 * time.Millisecond):
	}
	y := make([]byte, c.w*c.h)
	uv := make([]byte, c.w*c.h/2)
	for i := range y {
		y[i] = 157 // BT.709 limited range of R 20, G 220, B 30
	}
	for i := 0; i < len(uv); i += 2 {
		uv[i], uv[i+1] = 65, 48
	}
	return capture.NewFrame(codec.Frame{Format: codec.NV12, Width: c.w, Height: c.h, Data: y, Stride: c.w, UV: uv, UVStride: c.w},
		time.Now(), nil), nil
}

// TestEndToEndNegotiatedCodec streams through this machine's own encoders
// and decoders: the session takes the best codec both have in hardware,
// HEVC on a Mac, and a forced codec where both have it.
func TestEndToEndNegotiatedCodec(t *testing.T) {
	encs, err := encode.New()
	if err != nil {
		t.Skipf("no FFmpeg encoder available: %v", err)
	}
	decodes := client.MediaDecoders().Codecs()
	var best string
	for _, c := range encs.Codecs() {
		if slices.Contains(decodes, c) {
			best = c
			break
		}
	}
	t.Logf("encoders %v, hardware decoders and H.264 %v: %q", encs.Codecs(), decodes, best)
	if runtime.GOOS == "darwin" && best != codec.HEVC {
		t.Errorf("best codec %q on a Mac, want %q", best, codec.HEVC)
	}
	for _, tc := range []struct{ forced, want string }{{"", best}, {codec.H264, codec.H264}, {codec.HEVC, codec.HEVC}, {codec.AV1, codec.AV1}} {
		name := "auto"
		if tc.forced != "" {
			name = "forced " + tc.forced
		}
		t.Run(name, func(t *testing.T) {
			srv := server.New(server.Config{Capturer: nv12Capturer{320, 240}, Encoders: encs, Injector: &testInjector{events: make(chan string, 32)}, Display: noopDisplay{}})
			a, b := net.Pipe()
			ctx, cancel := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- srv.Serve(ctx, b) }()
			defer func() { cancel(); <-served }()

			gotFrame := make(chan color.RGBA, 16)
			s, err := client.Connect(a, client.Config{
				Presenter: &samplePresenter{onFrame: func(c color.RGBA) {
					select {
					case gotFrame <- c:
					default:
					}
				}},
				Codec: tc.forced, Width: 320, Height: 240, Scale: 1,
			})
			if tc.forced != "" && !slices.Contains(encs.Codecs(), tc.forced) {
				if !errors.Is(err, client.ErrNoCodec) {
					t.Fatalf("Connect forcing %s, which this machine lacks: %v, want ErrNoCodec", tc.forced, err)
				}
				t.Logf("forcing %s: %v", tc.forced, err)
				return
			}
			if err != nil {
				var ce *client.CodecError
				if errors.As(err, &ce) && ce.Local {
					t.Skipf("this machine encodes %s but does not decode it", tc.forced)
				}
				t.Fatal(err)
			}
			defer s.Close()
			select {
			case c := <-gotFrame:
				if c.G < 160 || c.R > 80 || c.B > 80 {
					t.Errorf("decoded center pixel = %+v, want green-dominant", c)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no %s picture decoded", s.Codec())
			}
			if s.Codec() != tc.want || s.Stats().Codec != tc.want {
				t.Errorf("Codec() %q, Stats().Codec %q, want %q", s.Codec(), s.Stats().Codec, tc.want)
			}
		})
	}
}
