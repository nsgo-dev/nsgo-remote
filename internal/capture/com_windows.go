package capture

import (
	"fmt"
	"syscall"
	"unsafe"
)

// com is a COM interface pointer: its first word is the virtual table.
type com struct{ vtbl *[128]uintptr }

// call invokes the interface's method at index i of its virtual table, as
// the headers order them, inherited methods first. Pointers converted to
// uintptr in its arguments stay put for the call, as for syscall's.
//
//go:uintptrescapes
func (o *com) call(i int, args ...uintptr) hresult {
	r, _, _ := syscall.SyscallN(o.vtbl[i], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return hresult(r)
}

func (o *com) query(iid *guid) (*com, error) {
	var out *com
	if hr := o.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))); hr.failed() {
		return nil, hr
	}
	return out, nil
}

func (o *com) addRef() { o.call(1) }

func (o *com) release() {
	if o != nil {
		o.call(2)
	}
}

type guid struct {
	d1     uint32
	d2, d3 uint16
	d4     [8]byte
}

type hresult int32

func (hr hresult) failed() bool  { return hr < 0 }
func (hr hresult) Error() string { return fmt.Sprintf("HRESULT 0x%08X", uint32(hr)) }

// The DXGI and Win32 errors capture tells apart.
const (
	errInvalidCall       hresult = -0x7785FFFF // DXGI_ERROR_INVALID_CALL 0x887A0001
	errWaitTimeout       hresult = -0x7785FFD9 // DXGI_ERROR_WAIT_TIMEOUT 0x887A0027
	errAccessLost        hresult = -0x7785FFDA // DXGI_ERROR_ACCESS_LOST 0x887A0026
	errNotFound          hresult = -0x7785FFFE // DXGI_ERROR_NOT_FOUND 0x887A0002
	errUnsupported       hresult = -0x7785FFFC // DXGI_ERROR_UNSUPPORTED 0x887A0004
	errDeviceRemoved     hresult = -0x7785FFFB // DXGI_ERROR_DEVICE_REMOVED 0x887A0005
	errDeviceReset       hresult = -0x7785FFF9 // DXGI_ERROR_DEVICE_RESET 0x887A0007
	errNotAvailable      hresult = -0x7785FFDE // DXGI_ERROR_NOT_CURRENTLY_AVAILABLE 0x887A0022
	errSessionDisconnect hresult = -0x7785FFD8 // DXGI_ERROR_SESSION_DISCONNECTED 0x887A0028
	errAccessDenied      hresult = -0x7FF8FFFB // E_ACCESSDENIED 0x80070005
	errInvalidArg        hresult = -0x7FF8FFA9 // E_INVALIDARG 0x80070057
)

var (
	iidDXGIFactory1   = guid{0x770aae78, 0xf26f, 0x4dba, [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	iidDXGIOutput1    = guid{0x00cddea8, 0x939b, 0x4b83, [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	iidDXGIOutput5    = guid{0x80a07424, 0xab52, 0x42eb, [8]byte{0x83, 0x3c, 0x0c, 0x42, 0xfd, 0x28, 0x2d, 0x98}}
	iidDXGIOutput6    = guid{0x068346e8, 0xaaec, 0x4b84, [8]byte{0xad, 0xd7, 0x13, 0x7f, 0x51, 0x3f, 0x77, 0xa1}}
	iidD3D11Texture2D = guid{0x6f15aaf2, 0xd208, 0x4e89, [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
)

// Virtual table indexes of the methods capture calls, from d3d11.h,
// d3dcommon.h and dxgi.h to dxgi1_6.h.
const (
	factoryEnumAdapters1 = 12

	adapterEnumOutputs = 7

	outputGetDesc          = 7
	output1DuplicateOutput = 22
	output5DuplicateOutput = 26
	output6GetDesc1        = 27

	duplAcquireNextFrame = 8
	duplReleaseFrame     = 14

	textureGetDesc = 10

	blobPointer = 3
	blobSize    = 4

	deviceCreateBuffer        = 3
	deviceCreateTexture2D     = 5
	deviceCreateSRV           = 7
	deviceCreateUAV           = 8
	deviceCreateComputeShader = 18

	contextDispatch    = 41
	contextMap         = 14
	contextUnmap       = 15
	contextCopy        = 47
	contextCSSetSRVs   = 67
	contextCSSetUAVs   = 68
	contextCSSetShader = 69
	contextCSSetCBs    = 71
)

// Constants of the D3D11 and DXGI headers.
const (
	formatFP16 = 10 // DXGI_FORMAT_R16G16B16A16_FLOAT
	formatR8G8 = 49 // DXGI_FORMAT_R8G8_UNORM
	formatR8   = 61 // DXGI_FORMAT_R8_UNORM
	formatBGRA = 87 // DXGI_FORMAT_B8G8R8A8_UNORM

	usageDefault   = 0 // D3D11_USAGE_DEFAULT
	usageImmutable = 1 // D3D11_USAGE_IMMUTABLE
	usageStaging   = 3 // D3D11_USAGE_STAGING

	bindConstantBuffer  = 0x4     // D3D11_BIND_CONSTANT_BUFFER
	bindShaderResource  = 0x8     // D3D11_BIND_SHADER_RESOURCE
	bindUnorderedAccess = 0x80    // D3D11_BIND_UNORDERED_ACCESS
	cpuAccessRead       = 0x20000 // D3D11_CPU_ACCESS_READ
	mapRead             = 1       // D3D11_MAP_READ

	createBGRASupport = 0x20 // D3D11_CREATE_DEVICE_BGRA_SUPPORT
	sdkVersion        = 7    // D3D11_SDK_VERSION

	// colorSpaceHDR10 is DXGI_COLOR_SPACE_RGB_FULL_G2084_NONE_P2020, an
	// output's color space with HDR on.
	colorSpaceHDR10 = 12

	rotation90  = 2 // DXGI_MODE_ROTATION_ROTATE90
	rotation180 = 3
	rotation270 = 4
)

type rect struct{ left, top, right, bottom int32 }

type outputDesc struct {
	name     [32]uint16
	coords   rect
	attached int32
	rotation uint32
	monitor  uintptr
}

// outputDesc1 is DXGI_OUTPUT_DESC1.
type outputDesc1 struct {
	outputDesc
	bitsPerColor uint32
	colorSpace   uint32
	primaries    [8]float32
	luminance    [3]float32
}

type frameInfo struct {
	lastPresent  int64
	lastMouse    int64
	accumulated  uint32
	coalesced    int32
	protected    int32
	pointerX     int32
	pointerY     int32
	pointerShown int32
	metadataSize uint32
	shapeSize    uint32
}

type texture2DDesc struct {
	width, height    uint32
	mipLevels        uint32
	arraySize        uint32
	format           uint32
	sampleCount      uint32
	sampleQuality    uint32
	usage, bind, cpu uint32
	misc             uint32
}

type bufferDesc struct {
	size, usage, bind, cpu, misc, stride uint32
}

type subresourceData struct {
	data         unsafe.Pointer
	pitch, slice uint32
}

type mappedSubresource struct {
	data       unsafe.Pointer
	rowPitch   uint32
	depthPitch uint32
}
