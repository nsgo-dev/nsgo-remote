package client

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/server"
)

func TestHardwareCodecs(t *testing.T) {
	sw := func(c string) codec.Capability { return codec.Capability{Codec: c, Name: c} }
	hw := func(c string) codec.Capability { return codec.Capability{Codec: c, Name: "hw", Hardware: true} }
	for _, tc := range []struct {
		name string
		caps []codec.Capability
		want []string
	}{
		{"software only", []codec.Capability{sw(codec.H264), sw(codec.HEVC)}, []string{codec.H264}},
		{"hevc hardware", []codec.Capability{hw(codec.H264), sw(codec.H264), hw(codec.HEVC), sw(codec.HEVC)}, []string{codec.HEVC, codec.H264}},
		{"every hardware", []codec.Capability{hw(codec.H264), hw(codec.HEVC), hw(codec.AV1)}, []string{codec.AV1, codec.HEVC, codec.H264}},
		{"av1 hardware", []codec.Capability{sw(codec.H264), sw(codec.HEVC), hw(codec.AV1)}, []string{codec.AV1, codec.H264}},
		{"none", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hardwareCodecs(tc.caps); !slices.Equal(got, tc.want) {
				t.Errorf("hardwareCodecs = %v, want %v", got, tc.want)
			}
		})
	}
}

// listDecoders offer codecs and decode soft too when forced to.
type listDecoders struct{ codecs, soft []string }

func (d listDecoders) Codecs() []string { return d.codecs }
func (d listDecoders) New(string, int, int) (Decoder, error) {
	return pictureDecoder{}, nil
}
func (d listDecoders) decodes(name string) bool {
	return slices.Contains(d.codecs, name) || slices.Contains(d.soft, name)
}

// listEncoders offer codecs and report each codec they open.
type listEncoders struct {
	codecs []string
	opened chan string
}

func (e listEncoders) Codecs() []string { return e.codecs }
func (e listEncoders) New(name string, _, _ int) (server.Encoder, error) {
	select {
	case e.opened <- name:
	default:
	}
	return unitEncoder{}, nil
}

func TestNegotiateCodec(t *testing.T) {
	const av1, hevc, h264 = codec.AV1, codec.HEVC, codec.H264
	for _, tc := range []struct {
		name           string
		server, client []string
		soft           []string // the client decodes these only in software
		forced         string
		want           string
		err            *CodecError // with want empty: nil for ErrNoCodec
	}{
		{name: "common av1", server: []string{av1, hevc, h264}, client: []string{av1, hevc, h264}, want: av1},
		{name: "common hevc", server: []string{av1, hevc, h264}, client: []string{hevc, h264}, want: hevc},
		{name: "hevc on server only", server: []string{hevc, h264}, client: []string{h264}, soft: []string{hevc}, want: h264},
		{name: "av1 on client only", server: []string{hevc, h264}, client: []string{av1, h264}, want: h264},
		{name: "server order wins", server: []string{hevc, h264, av1}, client: []string{av1, hevc, h264}, want: hevc},
		{name: "forced h264", server: []string{av1, hevc, h264}, client: []string{av1, hevc, h264}, forced: h264, want: h264},
		{name: "forced software hevc", server: []string{hevc, h264}, client: []string{h264}, soft: []string{hevc}, forced: hevc, want: hevc},
		{name: "forced av1 not encoded", server: []string{hevc, h264}, client: []string{av1, h264}, forced: av1, err: &CodecError{Codec: av1}},
		{name: "forced av1 not decoded", server: []string{av1, h264}, client: []string{hevc, h264}, forced: av1, err: &CodecError{Codec: av1, Local: true}},
		{name: "nothing common", server: []string{hevc}, client: []string{h264}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enc := listEncoders{codecs: tc.server, opened: make(chan string, 1)}
			srv := server.New(server.Config{Capturer: tickCapturer{}, Encoders: enc, Injector: nopInjector{}, Display: nopDisplay{}})
			a, b := net.Pipe()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			served := make(chan error, 1)
			go func() { served <- srv.Serve(ctx, b) }()

			s, err := Connect(a, Config{Decoders: listDecoders{tc.client, tc.soft}, Codec: tc.forced, Width: 64, Height: 64, Scale: 1})
			if tc.want == "" {
				if s != nil {
					s.Close()
				}
				var ce *CodecError
				switch {
				case !errors.Is(err, ErrNoCodec):
					t.Fatalf("Connect = %v, want ErrNoCodec", err)
				case tc.err == nil && errors.As(err, &ce):
					t.Fatalf("Connect = %v, want plain ErrNoCodec", err)
				case tc.err != nil && (!errors.As(err, &ce) || *ce != *tc.err):
					t.Fatalf("Connect = %#v, want %#v", err, tc.err)
				}
				if tc.err == nil || !tc.err.Local {
					// The server refuses the session as well.
					if err := <-served; !errors.Is(err, server.ErrNoCodec) {
						t.Errorf("Serve = %v, want ErrNoCodec", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("Connect: %v", err)
			}
			defer s.Close()
			if s.Codec() != tc.want || s.Stats().Codec != tc.want {
				t.Errorf("Codec() = %q, Stats().Codec = %q, want %q", s.Codec(), s.Stats().Codec, tc.want)
			}
			select {
			case got := <-enc.opened:
				if got != tc.want {
					t.Errorf("server opened a %s encoder, want %s", got, tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the server opened no encoder")
			}
		})
	}
}
