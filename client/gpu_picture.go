package client

import (
	"encoding/binary"
	"math"
	"sync"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/gpu"
)

// pictureWGSL draws a picture's NV12 planes as R'G'B' on the quad its
// uniforms place, sampling both planes linearly.
const pictureWGSL = `
struct Params {
	// The picture's left, top, right and bottom in clip space.
	rect: vec4<f32>,
	// Rows of the matrix turning (Y, U, V, 1) into R'G'B'.
	r: vec4<f32>,
	g: vec4<f32>,
	b: vec4<f32>,
	// x is 1 where the target encodes sRGB itself.
	flags: vec4<f32>,
}

@group(0) @binding(0) var<uniform> params: Params;
@group(0) @binding(1) var luma: texture_2d<f32>;
@group(0) @binding(2) var chroma: texture_2d<f32>;
@group(0) @binding(3) var sampler_linear: sampler;

struct Corner {
	@builtin(position) position: vec4<f32>,
	@location(0) uv: vec2<f32>,
}

@vertex
fn vs_main(@builtin(vertex_index) i: u32) -> Corner {
	let uv = vec2<f32>(f32(i & 1u), f32((i >> 1u) & 1u));
	var out: Corner;
	out.position = vec4<f32>(mix(params.rect.xy, params.rect.zw, uv), 0.0, 1.0);
	out.uv = uv;
	return out;
}

@fragment
fn fs_main(corner: Corner) -> @location(0) vec4<f32> {
	let yuv = vec4<f32>(textureSample(luma, sampler_linear, corner.uv).r, textureSample(chroma, sampler_linear, corner.uv).rg, 1.0);
	var rgb = clamp(vec3<f32>(dot(params.r, yuv), dot(params.g, yuv), dot(params.b, yuv)), vec3<f32>(0.0), vec3<f32>(1.0));
	if (params.flags.x > 0.5) {
		rgb = select(pow((rgb + vec3<f32>(0.055)) / 1.055, vec3<f32>(2.4)), rgb / 12.92, rgb <= vec3<f32>(0.04045));
	}
	return vec4<f32>(rgb, 1.0);
}
`

var pictureShader = sync.OnceValues(func() (*gpu.ShaderModule, error) {
	return gpu.CompileWGSL(pictureWGSL)
})

// pictureUniformSize is the size of pictureWGSL's Params.
const pictureUniformSize = 5 * 16

// pictureUniforms packs pictureWGSL's Params for the picture placed at pic
// in a view of box, drawn on a surface of width×height pixels whose format
// encodes sRGB where srgb says. The picture's edges fall on whole pixels.
func pictureUniforms(pic core.Bounds, box core.Size, width, height int, m yuvMatrix, srgb bool) [pictureUniformSize]byte {
	var u [pictureUniformSize]byte
	put := func(i int, v float32) { binary.LittleEndian.PutUint32(u[i*4:], math.Float32bits(v)) }
	if box.Width > 0 && box.Height > 0 && width > 0 && height > 0 {
		sx, sy := float64(width)/float64(box.Width), float64(height)/float64(box.Height)
		x := func(p core.Points) float32 { return float32(2*math.Round(float64(p)*sx)/float64(width) - 1) }
		y := func(p core.Points) float32 { return float32(1 - 2*math.Round(float64(p)*sy)/float64(height)) }
		put(0, x(pic.Origin.X))
		put(1, y(pic.Origin.Y))
		put(2, x(pic.Origin.X+pic.Size.Width))
		put(3, y(pic.Origin.Y+pic.Size.Height))
	}
	for r, row := range m {
		for c, v := range row {
			put(4+r*4+c, v)
		}
	}
	if srgb {
		put(16, 1)
	}
	return u
}

// pictureRenderer holds one device's resources for drawing NV12 planes.
type pictureRenderer struct {
	dev           *gpu.Device
	pipe          *gpu.Pipeline
	layout        *gpu.BindGroupLayout
	sampler       *gpu.Sampler
	params        *gpu.Buffer
	luma, chroma  *gpu.Texture
	group         *gpu.BindGroup
	width, height int
}

// newPictureRenderer makes the pipeline and what it binds on dev, scoped to
// cx.
func newPictureRenderer(cx *core.Scope, dev *gpu.Device) (*pictureRenderer, error) {
	shader, err := pictureShader()
	if err != nil {
		return nil, err
	}
	r := &pictureRenderer{dev: dev}
	if r.layout, err = dev.CreateBindGroupLayout(cx, []gpu.BindGroupLayoutEntry{
		{Binding: 0, Visibility: gpu.StageVertex | gpu.StageFragment, Type: gpu.BindingUniform},
		{Binding: 1, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
		{Binding: 2, Visibility: gpu.StageFragment, Type: gpu.BindingTexture},
		{Binding: 3, Visibility: gpu.StageFragment, Type: gpu.BindingSampler},
	}); err != nil {
		return nil, err
	}
	if r.pipe, err = dev.CreatePipeline(cx, gpu.PipelineDesc{
		Label:     "picture",
		Vertex:    gpu.ShaderStage{Module: shader, EntryPoint: "vs_main"},
		Fragment:  gpu.ShaderStage{Module: shader, EntryPoint: "fs_main"},
		Layouts:   []*gpu.BindGroupLayout{r.layout},
		Primitive: gpu.PrimitiveState{Topology: gpu.TopologyTriangleStrip},
		Targets:   []gpu.ColorTargetState{{Format: dev.SurfaceFormat()}},
	}); err != nil {
		return nil, err
	}
	if r.sampler, err = dev.CreateSampler(cx, gpu.SamplerDesc{
		MinFilter: gpu.FilterLinear, MagFilter: gpu.FilterLinear,
		AddressU: gpu.AddressClampToEdge, AddressV: gpu.AddressClampToEdge,
	}); err != nil {
		return nil, err
	}
	if r.params, err = dev.CreateBuffer(cx, gpu.BufferDesc{Label: "picture", Size: pictureUniformSize, Usage: gpu.UsageUniform | gpu.UsageCopyDst}); err != nil {
		return nil, err
	}
	return r, nil
}

// upload hands f's planes, never written again, to the device for the
// textures, made anew for a new size.
func (r *pictureRenderer) upload(cx *core.Scope, f *codec.Frame) error {
	if r.group == nil || f.Width != r.width || f.Height != r.height {
		if r.group != nil {
			r.group.Close()
			r.luma.Close()
			r.chroma.Close()
		}
		r.luma, r.chroma, r.group = nil, nil, nil
		usage := gpu.TextureSampled | gpu.TextureCopyDst
		var err error
		if r.luma, err = r.dev.CreateTexture(cx, gpu.TextureDesc{Label: "luma", Width: uint32(f.Width), Height: uint32(f.Height), Format: gpu.FormatR8Unorm, Usage: usage}); err != nil {
			return err
		}
		if r.chroma, err = r.dev.CreateTexture(cx, gpu.TextureDesc{Label: "chroma", Width: uint32((f.Width + 1) / 2), Height: uint32((f.Height + 1) / 2), Format: gpu.FormatRG8Unorm, Usage: usage}); err != nil {
			return err
		}
		if r.group, err = r.dev.CreateBindGroup(cx, r.layout, []gpu.BindGroupEntry{
			{Binding: 0, Buffer: r.params},
			{Binding: 1, Texture: r.luma},
			{Binding: 2, Texture: r.chroma},
			{Binding: 3, Sampler: r.sampler},
		}); err != nil {
			return err
		}
		r.width, r.height = f.Width, f.Height
	}
	stride := f.Stride
	if stride == 0 {
		stride = f.Width
	}
	uvStride := f.UVStride
	if uvStride == 0 {
		uvStride = stride
	}
	r.dev.WriteTexture(r.luma, gpu.TextureCopy{Texture: r.luma}, f.Data, gpu.DataLayout{BytesPerRow: uint32(stride), RowsPerImage: uint32(f.Height)})
	r.dev.WriteTexture(r.chroma, gpu.TextureCopy{Texture: r.chroma}, f.UV, gpu.DataLayout{BytesPerRow: uint32(uvStride), RowsPerImage: uint32((f.Height + 1) / 2)})
	return nil
}

// draw clears the surface to background and draws the picture where u
// places it.
func (r *pictureRenderer) draw(f *gpu.Frame, u [pictureUniformSize]byte, background core.Color) {
	r.dev.WriteBuffer(r.params, 0, u[:])
	pass := f.BeginRenderPass(gpu.RenderPassDesc{ColorAttachments: []gpu.ColorAttachment{{
		LoadOp: gpu.LoadClear, StoreOp: gpu.StoreStore, ClearColor: background,
	}}})
	pass.SetPipeline(r.pipe)
	pass.SetBindGroup(0, r.group)
	pass.Draw(4, 0)
	pass.End()
}

// gpuPicture draws a session's pictures as NV12 planes in a gpu.View that
// fills its parent. It calls failed when the GPU or the decoder cannot, so
// View draws through core.Image instead, and sized as the picture's size
// changes.
type gpuPicture struct {
	session    *Session
	placed     func() core.Bounds
	box        func() core.Size
	background core.Color
	sized      func(width, height int)
	failed     func()
	testID     string
}

// Render implements core.Node.
func (p gpuPicture) Render(cx *core.Scope) core.Node {
	frames := &p.session.frames
	var (
		r             *pictureRenderer
		seen          uint64
		drawn         [pictureUniformSize]byte
		background    core.Color
		dirty, failed bool
	)
	fail := func() {
		if !failed {
			failed, r = true, nil
			p.failed()
		}
	}
	cx.Cleanup(func() { frames.setNV12(false) })

	return gpu.ViewProps{
		TestID: p.testID,
		Style: core.Style{
			Position: core.Absolute,
			Top:      core.Pt(0),
			Left:     core.Pt(0),
			Right:    core.Pt(0),
			Bottom:   core.Pt(0),
		},
		OnReady: func(dev *gpu.Device) {
			if failed {
				return
			}
			// A restored device starts without the old one's resources, so
			// the newest planes go up again.
			var err error
			if r, err = newPictureRenderer(cx, dev); err != nil || !frames.setNV12(true) {
				fail()
				return
			}
			seen, dirty = 0, true
		},
		OnFrame: func(f *gpu.Frame) {
			if r == nil {
				return
			}
			if frames.refusedNV12() {
				fail()
				return
			}
			planes, seq, fresh := frames.takePlanes(seen)
			if fresh {
				seen = seq
				w, h := r.width, r.height
				if r.upload(cx, planes) != nil {
					fail()
					return
				}
				if r.width != w || r.height != h {
					p.sized(r.width, r.height)
				}
				dirty = true
			}
			if r.group == nil {
				return
			}
			fw, fh := f.Size()
			u := pictureUniforms(p.placed(), p.box(), fw, fh, streamMatrix, r.dev.SurfaceFormat().IsSRGB())
			// A render pass clears to a literal color, not a theme's token.
			bg := core.Untracked(cx, func() core.Color { return cx.ResolveColor(p.background) })
			if !dirty && u == drawn && bg == background {
				// The surface keeps the last picture drawn.
				return
			}
			dirty, drawn, background = false, u, bg
			r.draw(f, u, bg)
			if fresh && drawnHook != nil {
				drawnHook(p.session)
			}
		},
		OnResize:     func(int, int) { dirty = true },
		OnDeviceLost: func(gpu.DeviceLostEvent) { r = nil },
		OnError:      func(gpu.Error) { fail() },
	}
}
