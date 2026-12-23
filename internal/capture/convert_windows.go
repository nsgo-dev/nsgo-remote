package capture

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"github.com/nsgo-dev/nsgo-remote/internal/windows"
)

// toNV12 is the compute shader that turns the desktop into the planes of
// NV12 in BT.709's 16–235 range, which the encoders signal. Each thread
// makes a 2 × 2 block: four luma samples and their averaged chroma. An HDR
// desktop comes in linear scRGB, where SDR white is the user's SDR content
// brightness, so it is scaled back to SDR and encoded with sRGB's curve,
// as Windows decodes SDR content; brighter HDR content clips to white.
const toNV12 = `
Texture2D<float4> desktop : register(t0);
RWTexture2D<unorm float> luma : register(u0);
RWTexture2D<unorm float2> chroma : register(u1);
cbuffer params : register(b0) {
	float scale;    // scRGB to SDR, or 0 for an sRGB desktop
	uint rotation;  // DXGI_MODE_ROTATION
	uint2 size;     // the picture's
};

float3 pixel(uint2 p) {
	uint2 q = p;
	if (rotation == 2) q = uint2(p.y, size.x - 1 - p.x);
	else if (rotation == 3) q = size - 1 - p;
	else if (rotation == 4) q = uint2(size.y - 1 - p.y, p.x);
	float3 c = desktop[q].rgb;
	if (scale > 0) {
		c = saturate(c * scale);
		c = c <= 0.0031308 ? c * 12.92 : 1.055 * pow(c, 1.0 / 2.4) - 0.055;
	}
	return c;
}

static const float3 bt709 = float3(0.2126, 0.7152, 0.0722);

float y(float3 c) { return (16 + 219 * dot(c, bt709)) / 255; }

[numthreads(8, 8, 1)]
void main(uint3 id : SV_DispatchThreadID) {
	uint2 p = id.xy * 2;
	if (p.x >= size.x || p.y >= size.y) return;
	float3 c00 = pixel(p), c10 = pixel(p + uint2(1, 0));
	float3 c01 = pixel(p + uint2(0, 1)), c11 = pixel(p + uint2(1, 1));
	luma[p] = y(c00);
	luma[p + uint2(1, 0)] = y(c10);
	luma[p + uint2(0, 1)] = y(c01);
	luma[p + uint2(1, 1)] = y(c11);
	float3 c = (c00 + c10 + c01 + c11) / 4;
	float l = dot(c, bt709);
	chroma[id.xy] = (128 + 224 * float2((c.b - l) / 1.8556, (c.r - l) / 1.5748)) / 255;
}
`

var (
	d3dcompiler = syscall.NewLazyDLL("d3dcompiler_47.dll")
	d3dCompile  = d3dcompiler.NewProc("D3DCompile")

	getDisplayConfigBufferSizes = windows.User32.NewProc("GetDisplayConfigBufferSizes")
	queryDisplayConfig          = windows.User32.NewProc("QueryDisplayConfig")
	displayConfigGetDeviceInfo  = windows.User32.NewProc("DisplayConfigGetDeviceInfo")

	shaderOnce sync.Once
	shader     []byte
	shaderErr  error
)

// compiled returns toNV12's bytecode, compiled once by the system's
// d3dcompiler_47.dll.
func compiled() ([]byte, error) {
	shaderOnce.Do(func() {
		if shaderErr = d3dcompiler.Load(); shaderErr != nil {
			return
		}
		src := []byte(toNV12)
		entry, target := []byte("main\x00"), []byte("cs_5_0\x00")
		const optimizationLevel3 = 1 << 15
		var code, msgs *com
		hr := hresult(callProc(d3dCompile, uintptr(unsafe.Pointer(&src[0])), uintptr(len(src)), 0, 0, 0,
			uintptr(unsafe.Pointer(&entry[0])), uintptr(unsafe.Pointer(&target[0])), optimizationLevel3, 0,
			uintptr(unsafe.Pointer(&code)), uintptr(unsafe.Pointer(&msgs))))
		if hr.failed() {
			shaderErr = fmt.Errorf("capture: compiling the NV12 shader: %w: %s", hr, blobBytes(msgs))
			msgs.release()
			return
		}
		msgs.release()
		shader = blobBytes(code)
		code.release()
	})
	return shader, shaderErr
}

func blobBytes(b *com) []byte {
	if b == nil {
		return nil
	}
	p, _, _ := syscall.SyscallN(b.vtbl[blobPointer], uintptr(unsafe.Pointer(b)))
	n, _, _ := syscall.SyscallN(b.vtbl[blobSize], uintptr(unsafe.Pointer(b)))
	// The buffer is the blob's, not Go's.
	return append([]byte(nil), unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), n)...)
}

// converter runs toNV12 on a device: from src, a copy of the desktop, into
// the luma and chroma planes.
type converter struct {
	src, srv          *com
	luma, chroma      *com
	lumaUAV, chromaUA *com
	cs, params        *com
}

// params is toNV12's constant buffer.
type params struct {
	scale         float32
	rotation      uint32
	width, height uint32
}

// newConverter prepares toNV12 for a desktop texture of desc, turned by
// rotation into a w × h picture, scaling HDR's scRGB by scale.
func newConverter(device *com, desc texture2DDesc, w, h int, rotation uint32, scale float32) (c *converter, err error) {
	code, err := compiled()
	if err != nil {
		return nil, err
	}
	c = &converter{}
	defer func() {
		if err != nil {
			c.close()
			c = nil
		}
	}()
	if c.src, err = texture(device, int(desc.width), int(desc.height), desc.format, usageDefault, bindShaderResource, 0); err != nil {
		return nil, err
	}
	if c.luma, err = texture(device, w, h, formatR8, usageDefault, bindUnorderedAccess, 0); err != nil {
		return nil, err
	}
	if c.chroma, err = texture(device, w/2, h/2, formatR8G8, usageDefault, bindUnorderedAccess, 0); err != nil {
		return nil, err
	}
	if hr := device.call(deviceCreateSRV, uintptr(unsafe.Pointer(c.src)), 0, uintptr(unsafe.Pointer(&c.srv))); hr.failed() {
		return nil, fmt.Errorf("capture: CreateShaderResourceView: %w", hr)
	}
	if hr := device.call(deviceCreateUAV, uintptr(unsafe.Pointer(c.luma)), 0, uintptr(unsafe.Pointer(&c.lumaUAV))); hr.failed() {
		return nil, fmt.Errorf("capture: CreateUnorderedAccessView: %w", hr)
	}
	if hr := device.call(deviceCreateUAV, uintptr(unsafe.Pointer(c.chroma)), 0, uintptr(unsafe.Pointer(&c.chromaUA))); hr.failed() {
		return nil, fmt.Errorf("capture: CreateUnorderedAccessView: %w", hr)
	}
	if desc.format != formatFP16 {
		scale = 0
	}
	p := params{scale: scale, rotation: rotation, width: uint32(w), height: uint32(h)}
	bd := bufferDesc{size: uint32(unsafe.Sizeof(p)), usage: usageImmutable, bind: bindConstantBuffer}
	data := subresourceData{data: unsafe.Pointer(&p)}
	if hr := device.call(deviceCreateBuffer, uintptr(unsafe.Pointer(&bd)), uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&c.params))); hr.failed() {
		return nil, fmt.Errorf("capture: CreateBuffer: %w", hr)
	}
	if hr := device.call(deviceCreateComputeShader, uintptr(unsafe.Pointer(&code[0])), uintptr(len(code)), 0, uintptr(unsafe.Pointer(&c.cs))); hr.failed() {
		return nil, fmt.Errorf("capture: CreateComputeShader: %w", hr)
	}
	return c, nil
}

// run queues the conversion of desktop, of the format and size the
// converter was made for, into its planes.
func (c *converter) run(ctx, desktop *com, w, h int) {
	ctx.call(contextCopy, uintptr(unsafe.Pointer(c.src)), uintptr(unsafe.Pointer(desktop)))
	ctx.call(contextCSSetShader, uintptr(unsafe.Pointer(c.cs)), 0, 0)
	ctx.call(contextCSSetCBs, 0, 1, uintptr(unsafe.Pointer(&c.params)))
	ctx.call(contextCSSetSRVs, 0, 1, uintptr(unsafe.Pointer(&c.srv)))
	uavs := [2]*com{c.lumaUAV, c.chromaUA}
	ctx.call(contextCSSetUAVs, 0, 2, uintptr(unsafe.Pointer(&uavs[0])), 0)
	ctx.call(contextDispatch, uintptr((w/2+7)/8), uintptr((h/2+7)/8), 1)
	// The planes are copied next, which they cannot be while bound.
	uavs = [2]*com{}
	ctx.call(contextCSSetUAVs, 0, 2, uintptr(unsafe.Pointer(&uavs[0])), 0)
}

func (c *converter) close() {
	if c == nil {
		return
	}
	for _, o := range []**com{&c.params, &c.cs, &c.chromaUA, &c.lumaUAV, &c.srv, &c.chroma, &c.luma, &c.src} {
		(*o).release()
		*o = nil
	}
}

func texture(device *com, w, h int, format, usage, bind, cpu uint32) (*com, error) {
	desc := texture2DDesc{
		width: uint32(w), height: uint32(h), mipLevels: 1, arraySize: 1, format: format,
		sampleCount: 1, usage: usage, bind: bind, cpu: cpu,
	}
	var tex *com
	if hr := device.call(deviceCreateTexture2D, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&tex))); hr.failed() {
		return nil, fmt.Errorf("capture: CreateTexture2D: %w", hr)
	}
	return tex, nil
}

// The DisplayConfig structures sdrScale reads, from wingdi.h.
type (
	luid struct {
		low  uint32
		high int32
	}
	pathInfo struct {
		sourceAdapter luid
		sourceID      uint32
		sourceMode    uint32
		sourceStatus  uint32
		targetAdapter luid
		targetID      uint32
		targetRest    [9]uint32
		flags         uint32
	}
	deviceInfoHeader struct {
		kind, size uint32
		adapter    luid
		id         uint32
	}
)

// sdrScale returns the factor that brings the HDR output named name's
// scRGB back to SDR: the inverse of its SDR white level, in scRGB's
// units of 80 nits.
func sdrScale(name [32]uint16) (float32, error) {
	const onlyActivePaths = 2 // QDC_ONLY_ACTIVE_PATHS
	var nPaths, nModes uint32
	if r, _, _ := getDisplayConfigBufferSizes.Call(onlyActivePaths, uintptr(unsafe.Pointer(&nPaths)), uintptr(unsafe.Pointer(&nModes))); r != 0 {
		return 0, fmt.Errorf("capture: GetDisplayConfigBufferSizes: %w", syscall.Errno(r))
	}
	paths := make([]pathInfo, nPaths)
	modes := make([][64]byte, nModes)
	if nPaths == 0 {
		return 0, errors.New("capture: no active display paths")
	}
	var modePtr uintptr
	if nModes > 0 {
		modePtr = uintptr(unsafe.Pointer(&modes[0]))
	}
	if r, _, _ := queryDisplayConfig.Call(onlyActivePaths, uintptr(unsafe.Pointer(&nPaths)), uintptr(unsafe.Pointer(&paths[0])),
		uintptr(unsafe.Pointer(&nModes)), modePtr, 0); r != 0 {
		return 0, fmt.Errorf("capture: QueryDisplayConfig: %w", syscall.Errno(r))
	}
	for _, p := range paths[:nPaths] {
		source := struct {
			header deviceInfoHeader
			name   [32]uint16
		}{header: deviceInfoHeader{kind: 1, adapter: p.sourceAdapter, id: p.sourceID}} // DISPLAYCONFIG_DEVICE_INFO_GET_SOURCE_NAME
		source.header.size = uint32(unsafe.Sizeof(source))
		if r, _, _ := displayConfigGetDeviceInfo.Call(uintptr(unsafe.Pointer(&source))); r != 0 || source.name != name {
			continue
		}
		white := struct {
			header deviceInfoHeader
			level  uint32
		}{header: deviceInfoHeader{kind: 11, adapter: p.targetAdapter, id: p.targetID}} // DISPLAYCONFIG_DEVICE_INFO_GET_SDR_WHITE_LEVEL
		white.header.size = uint32(unsafe.Sizeof(white))
		if r, _, _ := displayConfigGetDeviceInfo.Call(uintptr(unsafe.Pointer(&white))); r != 0 {
			return 0, fmt.Errorf("capture: reading the SDR white level: %w", syscall.Errno(r))
		}
		if white.level == 0 {
			break
		}
		// The level is in thousandths of scRGB's 1.0.
		return 1000 / float32(white.level), nil
	}
	return 0, errors.New("capture: no SDR white level for the primary output")
}
