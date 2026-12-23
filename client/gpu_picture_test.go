package client

import (
	"encoding/binary"
	"image"
	"image/color"
	"math"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	// The test host, so nsgo test -target draws on the platform's GPU.
	_ "github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// fakeNV12Decoders decode as fakeDecoders do, into NV12 planes as well.
type fakeNV12Decoders struct{ fakeDecoders }

func (d *fakeNV12Decoders) New(_ string, w, h int) (Decoder, error) {
	return &fakeNV12Decoder{fakeDecoder{d: &d.fakeDecoders, w: w, h: h}}, nil
}

type fakeNV12Decoder struct{ fakeDecoder }

func (f *fakeNV12Decoder) DecodeNV12(unit []byte) (*codec.Frame, error) {
	img, err := f.Decode(unit)
	if err != nil {
		return nil, err
	}
	return rgbaToNV12(img.(*image.RGBA)), nil
}

// solid returns a w×h picture of c.
func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

func near(a, b color.RGBA, tolerance int) bool {
	d := func(x, y uint8) bool { return math.Abs(float64(x)-float64(y)) <= float64(tolerance) }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B)
}

func TestYUVMatrix(t *testing.T) {
	apply := func(m yuvMatrix, y, u, v uint8) color.RGBA {
		s := [4]float64{float64(y) / 255, float64(u) / 255, float64(v) / 255, 1}
		var out [3]uint8
		for c := range 3 {
			x := float64(m[c][0])*s[0] + float64(m[c][1])*s[1] + float64(m[c][2])*s[2] + float64(m[c][3])
			out[c] = uint8(math.Round(min(max(x, 0), 1) * 255))
		}
		return color.RGBA{out[0], out[1], out[2], 255}
	}
	bt709 := newYUVMatrix(false, false)
	for _, tc := range []struct {
		y, u, v uint8
		want    color.RGBA
	}{
		{235, 128, 128, color.RGBA{255, 255, 255, 255}},
		{16, 128, 128, color.RGBA{0, 0, 0, 255}},
		{126, 128, 128, color.RGBA{128, 128, 128, 255}},
		// BT.709's limited-range primaries.
		{63, 102, 240, color.RGBA{255, 0, 0, 255}},
		{173, 42, 26, color.RGBA{0, 255, 0, 255}},
		{32, 240, 118, color.RGBA{0, 0, 255, 255}},
	} {
		if got := apply(bt709, tc.y, tc.u, tc.v); !near(got, tc.want, 1) {
			t.Errorf("BT.709 (%d, %d, %d) = %v, want %v", tc.y, tc.u, tc.v, got, tc.want)
		}
	}
	// Full-range BT.601 is JPEG's, which Go's image/color converts.
	bt601 := newYUVMatrix(true, true)
	for _, s := range [][3]uint8{{0, 128, 128}, {255, 128, 128}, {76, 85, 255}, {150, 44, 21}, {29, 255, 107}, {200, 100, 160}} {
		r, g, b := color.YCbCrToRGB(s[0], s[1], s[2])
		if got, want := apply(bt601, s[0], s[1], s[2]), (color.RGBA{r, g, b, 255}); !near(got, want, 1) {
			t.Errorf("BT.601 full %v = %v, want %v", s, got, want)
		}
	}
}

func TestNV12Conversions(t *testing.T) {
	colors := []color.RGBA{{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {255, 255, 255, 255}, {0, 0, 0, 255}, {32, 128, 224, 255}}
	for _, c := range colors {
		// An odd size has chroma for a lone last column and row.
		f := rgbaToNV12(solid(5, 3, c))
		if f.Width != 5 || f.Height != 3 || f.Stride != 5 || len(f.Data) != 15 || f.UVStride != 6 || len(f.UV) != 12 {
			t.Fatalf("planes of 5x3: %+v", f)
		}
		back := nv12ToRGBA(f)
		for _, at := range []image.Point{{0, 0}, {4, 2}} {
			if got := back.RGBAAt(at.X, at.Y); !near(got, c, 2) {
				t.Errorf("%v round trip at %v = %v", c, at, got)
			}
		}
	}
}

func TestPictureUniforms(t *testing.T) {
	box := core.Size{Width: 400, Height: 200}
	// 160x100 fits as 320x200 at (40, 0); the surface has twice the points.
	u := pictureUniforms(fitRect(box, 160, 100), box, 800, 400, streamMatrix, false)
	f := func(i int) float32 { return math.Float32frombits(binary.LittleEndian.Uint32(u[i*4:])) }
	if got := [4]float32{f(0), f(1), f(2), f(3)}; got != [4]float32{-0.8, 1, 0.8, -1} {
		t.Errorf("pillarboxed rect = %v, want [-0.8 1 0.8 -1]", got)
	}
	for r := range 3 {
		for c := range 4 {
			if f(4+r*4+c) != streamMatrix[r][c] {
				t.Fatalf("matrix row %d = %v, want %v", r, u[16+r*16:32+r*16], streamMatrix[r])
			}
		}
	}
	if f(16) != 0 {
		t.Error("sRGB flag set for a linear target")
	}

	// Letterboxed 200x100 in 200x200 at 3 pixels a point: edges on whole
	// pixels, (0, 150) to (600, 450) of 600x600.
	box = core.Size{Width: 200, Height: 200}
	u = pictureUniforms(fitRect(box, 200, 100), box, 600, 600, streamMatrix, true)
	if got := [4]float32{f(0), f(1), f(2), f(3)}; got != [4]float32{-1, 0.5, 1, -0.5} {
		t.Errorf("letterboxed rect = %v, want [-1 0.5 1 -0.5]", got)
	}
	if f(16) != 1 {
		t.Error("sRGB flag missing for an sRGB target")
	}

	// A zoomed picture runs past the surface.
	u = pictureUniforms(core.Bounds{Origin: core.Point{X: -100, Y: -50}, Size: core.Size{Width: 400, Height: 300}}, box, 200, 200, streamMatrix, false)
	if got := [4]float32{f(0), f(1), f(2), f(3)}; got != [4]float32{-2, 1.5, 2, -1.5} {
		t.Errorf("zoomed rect = %v, want [-2 1.5 2 -1.5]", got)
	}

	// Nothing to place before the view or surface has a size.
	u = pictureUniforms(core.Bounds{}, core.Size{}, 0, 0, streamMatrix, false)
	if got := [4]float32{f(0), f(1), f(2), f(3)}; got != [4]float32{} {
		t.Errorf("empty rect = %v", got)
	}
}

func TestPictureShaderTranslates(t *testing.T) {
	m, err := pictureShader()
	if err != nil {
		t.Fatal(err)
	}
	if !m.HasVertexEntry("vs_main") || !m.HasFragmentEntry("fs_main") {
		t.Fatal("picture shader lacks its entry points")
	}
	// nsgo test links every backend's writer, go test the host's.
	src, err := gpu.TranslateShaderModule(m)
	if err != nil {
		t.Fatal(err)
	}
	if src.MSL == "" && src.HLSLPixel == "" && src.GLSLFragment == "" && src.GLESFragment == "" {
		t.Fatal("no backend translated the picture shader")
	}
	t.Logf("translated: MSL %d, HLSL %d, GLSL %d, GLES %d, WGSL %d bytes", len(src.MSL), len(src.HLSLPixel), len(src.GLSLFragment), len(src.GLESFragment), len(src.WGSL))
}

// TestPictureRendererSoftware draws planes through NSGo's software device:
// a 4x2 picture, red on the left and white on the right, letterboxed into
// 16x16 pixels.
func TestPictureRendererSoftware(t *testing.T) {
	sr := gpu.NewSoftwareRenderer(16, 16, gpu.FormatUndefined)
	defer sr.Close()
	dev := sr.Device()
	r, err := newPictureRenderer(nil, dev)
	if err != nil {
		t.Fatal(err)
	}
	red, white := color.RGBA{255, 0, 0, 255}, color.RGBA{255, 255, 255, 255}
	img := solid(4, 2, red)
	for y := range 2 {
		for x := 2; x < 4; x++ {
			img.SetRGBA(x, y, white)
		}
	}
	if err := r.upload(nil, rgbaToNV12(img)); err != nil {
		t.Fatal(err)
	}
	box := core.Size{Width: 16, Height: 16}
	bg := core.RGB(0x102030)
	f := dev.BeginFrame(time.Now())
	r.draw(f, pictureUniforms(fitRect(box, 4, 2), box, 16, 16, streamMatrix, dev.SurfaceFormat().IsSRGB()), bg)
	f.Submit()
	if err := sr.LastError(); err != nil {
		t.Fatal(err)
	}
	out := sr.Image()
	for _, tc := range []struct {
		x, y int
		want color.RGBA
	}{
		{8, 1, color.RGBA{0x10, 0x20, 0x30, 255}},
		{8, 14, color.RGBA{0x10, 0x20, 0x30, 255}},
		{1, 6, red},
		{2, 9, red},
		{14, 6, white},
		{13, 9, white},
	} {
		if got := out.RGBAAt(tc.x, tc.y); !near(got, tc.want, 3) {
			t.Errorf("pixel (%d, %d) = %v, want %v", tc.x, tc.y, got, tc.want)
		}
	}

	// A new size makes new textures.
	if err := r.upload(nil, rgbaToNV12(solid(6, 6, white))); err != nil {
		t.Fatal(err)
	}
	if r.width != 6 || r.height != 6 {
		t.Errorf("textures are %dx%d, want 6x6", r.width, r.height)
	}
}

func TestFrameStoreNV12Handoff(t *testing.T) {
	var fs frameStore
	blue := color.RGBA{32, 128, 224, 255}

	// A picture decoded before the GPU picture is ready becomes its planes.
	fs.pushPicture(solid(8, 4, blue))
	if !fs.setNV12(true) || !fs.wantsNV12() {
		t.Fatal("NV12 refused")
	}
	planes, seq, ok := fs.takePlanes(0)
	if !ok || planes.Width != 8 || planes.Height != 4 {
		t.Fatalf("converted planes = %+v, %v", planes, ok)
	}
	if _, _, ok := fs.takePlanes(seq); ok {
		t.Fatal("the same planes taken twice")
	}
	// Planes stay for a restored device to upload again.
	if again, _, ok := fs.takePlanes(0); !ok || again != planes {
		t.Fatal("planes gone once taken")
	}

	// Newer planes replace older ones without blocking.
	fs.pushNV12(rgbaToNV12(solid(8, 4, color.RGBA{255, 0, 0, 255})))
	newest := rgbaToNV12(solid(8, 4, color.RGBA{0, 255, 0, 255}))
	fs.pushNV12(newest)
	if got, next, ok := fs.takePlanes(seq); !ok || got != newest || next != seq+2 {
		t.Fatalf("took %p seq %d, want the newest at %d", got, next, seq+2)
	}

	// Back on RGBA, the newest planes become the picture to show.
	if fs.setNV12(false) || fs.wantsNV12() {
		t.Fatal("still decoding NV12")
	}
	img, changed := fs.present()
	if !changed || !near(img.RGBAAt(3, 2), color.RGBA{0, 255, 0, 255}, 2) {
		t.Fatalf("presented %v, want the newest planes in green", img.RGBAAt(3, 2))
	}
	if _, _, ok := fs.takePlanes(0); ok {
		t.Fatal("planes kept for RGBA pictures")
	}

	// Planes decoded as the view turned back go to RGBA.
	fs.pushNV12(rgbaToNV12(solid(8, 4, blue)))
	if img, changed := fs.present(); !changed || !near(img.RGBAAt(0, 0), blue, 2) {
		t.Fatal("late planes not shown as RGBA")
	}

	// A decoder without planes keeps RGBA.
	fs.refuseNV12()
	if fs.setNV12(true) || fs.wantsNV12() || !fs.refusedNV12() {
		t.Fatal("NV12 taken after a refusal")
	}
}

// atPoint is the pixel at a point of a 400-point-wide view's capture, which
// a platform takes in its own pixels.
func atPoint(img *image.RGBA, x, y int) color.RGBA {
	scale := float64(img.Bounds().Dx()) / 400
	return img.RGBAAt(int(float64(x)*scale), int(float64(y)*scale))
}

// waitGPU waits until the GPU picture's pixels pass check.
func waitGPU(t *testing.T, app *nsgotest.App, selector string, check func(*image.RGBA) bool) *image.RGBA {
	t.Helper()
	var img *image.RGBA
	app.WaitUntil(gpuWait, func() bool {
		app.Advance(16 * time.Millisecond)
		var err error
		img, err = app.GPUReadPixels(selector)
		return err == nil && img != nil && check(img)
	})
	return img
}

func TestViewDrawsOnGPU(t *testing.T) {
	dec := &fakeNV12Decoders{fakeDecoders{codecs: []string{"h264"}}}
	s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200)},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

	// Planes are wanted once the device is ready, before the first unit.
	app.WaitUntil(gpuWait, func() bool {
		app.Advance(16 * time.Millisecond)
		return s.frames.wantsNV12()
	})
	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	blue := color.RGBA{0x20, 0x80, 0xe0, 0xff}
	black := color.RGBA{0, 0, 0, 255}
	// 160x100 fits into 400x200 at x=[40, 360].
	waitGPU(t, app, "id:remote-gpu", func(img *image.RGBA) bool {
		return near(atPoint(img, 200, 100), blue, 3) && near(atPoint(img, 45, 5), blue, 3) &&
			near(atPoint(img, 20, 100), black, 0) && near(atPoint(img, 380, 100), black, 0)
	})
	s.frames.mu.Lock()
	rgba := s.frames.pending != nil || s.frames.shown != nil
	s.frames.mu.Unlock()
	if rgba {
		t.Error("RGBA pictures made while drawing on the GPU")
	}

	// The pointer maps onto the picture's pixels as before.
	app.MouseDownAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
	if p := nextMsg[*wire.Pointer](t, peer.received); p.X != 80 || p.Y != 50 {
		t.Errorf("mouse down = %+v, want (80,50)", p)
	}
	app.MouseUpAt("id:remote", core.Point{X: 200, Y: 100}, core.MouseButtonLeft)
	nextMsg[*wire.Pointer](t, peer.received)

	// An unchanged picture is drawn once.
	before := len(app.GPUFrames())
	for range 10 {
		app.Advance(16 * time.Millisecond)
	}
	if n := len(app.GPUFrames()) - before; n != 0 {
		t.Errorf("%d GPU frames submitted for an unchanged picture", n)
	}

	// New pictures are drawn, in their channels and full range.
	for _, c := range []color.RGBA{{0xff, 0xff, 0xff, 0xff}, {0x0c, 0x0c, 0x0c, 0xff}, {0xe0, 0x40, 0x20, 0xff}} {
		dec.mu.Lock()
		dec.color = c
		dec.mu.Unlock()
		peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Data: []byte{2}})
		waitGPU(t, app, "id:remote-gpu", func(img *image.RGBA) bool {
			return near(atPoint(img, 200, 100), c, 3)
		})
	}

	if nsgotest.Target() != "" {
		// Only the headless device loses itself on request.
		return
	}
	// A restored device draws the picture again.
	app.TriggerGPUDeviceLost("id:remote-gpu", nsgotest.GPULostReset, "test")
	app.RestoreGPUDevice("id:remote-gpu")
	waitGPU(t, app, "id:remote-gpu", func(img *image.RGBA) bool {
		return near(atPoint(img, 200, 100), dec.color, 3)
	})
}

// TestViewBackgroundTokenOnGPU checks a theme's color around the GPU
// picture, which a render pass cannot clear to unresolved.
func TestViewBackgroundTokenOnGPU(t *testing.T) {
	s, peer := connectPipe(t, &fakeNV12Decoders{fakeDecoders{codecs: []string{"h264"}}}, Config{Width: 400, Height: 200, Scale: 1})
	var want color.RGBA
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		r, g, b, _ := cx.ResolveColor(core.ColorDanger).Components()
		want = color.RGBA{uint8(math.Round(r * 255)), uint8(math.Round(g * 255)), uint8(math.Round(b * 255)), 255}
		return View{
			Session: s,
			TestID:  "remote",
			Style:   core.Style{Width: core.Pt(400), Height: core.Pt(200), Background: core.ColorDanger},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
	app.WaitUntil(gpuWait, func() bool {
		app.Advance(16 * time.Millisecond)
		return s.frames.wantsNV12()
	})
	peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
	waitGPU(t, app, "id:remote-gpu", func(img *image.RGBA) bool {
		return near(atPoint(img, 200, 100), color.RGBA{0x20, 0x80, 0xe0, 0xff}, 3) && near(atPoint(img, 20, 100), want, 1)
	})
}

func TestViewFallsBackFromGPU(t *testing.T) {
	wait := func(app *nsgotest.App, s *Session) {
		app.WaitUntil(gpuWait, func() bool {
			app.Advance(16 * time.Millisecond)
			s.frames.mu.Lock()
			defer s.frames.mu.Unlock()
			return s.frames.shown != nil
		})
	}
	start := func(t *testing.T, dec Decoders, opts ...nsgotest.Option) (*Session, *wirePeer, *nsgotest.App) {
		s, peer := connectPipe(t, dec, Config{Width: 400, Height: 200, Scale: 1})
		opts = append(opts, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			return View{Session: s, TestID: "remote", Style: core.Style{Width: core.Pt(400), Height: core.Pt(200)}}
		}, opts...)
		return s, peer, app
	}

	t.Run("NoGPU", func(t *testing.T) {
		if nsgotest.Target() != "" {
			t.Skip("a platform's GPU is there")
		}
		s, peer, app := start(t, &fakeNV12Decoders{fakeDecoders{codecs: []string{"h264"}}}, nsgotest.NoGPU())
		peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
		wait(app, s)
		if s.frames.wantsNV12() {
			t.Error("NV12 decoded without a GPU")
		}
		if app.Exists("id:remote-gpu") {
			t.Error("a GPU picture without a GPU")
		}
	})

	t.Run("RGBADecoder", func(t *testing.T) {
		s, peer, app := start(t, &fakeDecoders{codecs: []string{"h264"}})
		peer.conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
		wait(app, s)
		if !s.frames.refusedNV12() {
			t.Error("a decoder without planes was not refused")
		}
		app.WaitUntil(gpuWait, func() bool {
			app.Advance(16 * time.Millisecond)
			return !app.Exists("id:remote-gpu")
		})
	})
}

// gpuWait is how long a device may take to be ready and present, as a
// platform's does under nsgo test -target.
const gpuWait = 10 * time.Second
