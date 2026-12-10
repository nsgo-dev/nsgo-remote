package capture

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/windows"
	"github.com/oneo-me/nsgo-remote/server"
)

var (
	dxgi  = syscall.NewLazyDLL("dxgi.dll")
	d3d11 = syscall.NewLazyDLL("d3d11.dll")

	gdi32 = syscall.NewLazyDLL("gdi32.dll")

	createDXGIFactory1 = dxgi.NewProc("CreateDXGIFactory1")
	d3d11CreateDevice  = d3d11.NewProc("D3D11CreateDevice")

	getDC              = windows.User32.NewProc("GetDC")
	releaseDC          = windows.User32.NewProc("ReleaseDC")
	createCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	createDIBSection   = gdi32.NewProc("CreateDIBSection")
	selectObject       = gdi32.NewProc("SelectObject")
	bitBlt             = gdi32.NewProc("BitBlt")
	deleteDC           = gdi32.NewProc("DeleteDC")
	deleteObject       = gdi32.NewProc("DeleteObject")
)

const (
	// acquireTimeout bounds each wait for a desktop change, so Next notices
	// its context ending.
	acquireTimeout = 100 // milliseconds
	// minFrameInterval is just under a 60 Hz display's frame, so each of
	// its frames passes while faster displays are held near 60 fps.
	minFrameInterval = 15 * time.Millisecond
	// retryInterval is how long Next waits to duplicate the desktop again
	// after Windows took it away, as for a mode change or the secure desktop.
	retryInterval = 100 * time.Millisecond
)

// winCapturer duplicates the primary monitor's desktop with DXGI Desktop
// Duplication, which leaves the cursor out of the picture, and converts it
// to NV12 on the GPU with a compute shader.
type winCapturer struct {
	// mu serializes the immediate context between Next and frames' Done.
	mu   sync.Mutex
	dup  *duplication
	last time.Time
}

// New returns the Windows capturer. It fails in session 0, which has no
// desktop to duplicate.
func New() (server.Capturer, error) {
	if err := windows.Load(); err != nil {
		return nil, err
	}
	if err := errors.Join(dxgi.Load(), d3d11.Load(), gdi32.Load()); err != nil {
		return nil, fmt.Errorf("capture: %w", err)
	}
	return &winCapturer{}, nil
}

// Next returns the desktop once it changes, at most about 60 times a
// second, waiting until ctx is done. It duplicates the desktop on the first
// call of a session and again whenever Windows takes the duplication away,
// as a display mode change does, and lets it go when ctx is done.
func (c *winCapturer) Next(ctx context.Context) (server.Frame, error) {
	if wait := time.Until(c.last.Add(minFrameInterval)); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			c.stop()
			return nil, err
		}
		c.mu.Lock()
		f, err := c.next()
		c.mu.Unlock()
		if f != nil {
			c.last = f.CapturedAt
			return f, nil
		}
		if err != nil {
			if !lost(err) {
				c.stop()
				return nil, err
			}
			select {
			case <-time.After(retryInterval):
			case <-ctx.Done():
			}
		}
	}
}

// next returns the desktop if it changed within acquireTimeout, opening the
// duplication first if there is none. Errors that lose the duplication
// close it.
func (c *winCapturer) next() (*Frame, error) {
	if c.dup == nil {
		d, err := duplicate()
		if err != nil {
			return nil, err
		}
		c.dup = d
	}
	f, err := c.dup.frame(&c.mu)
	if err != nil && err != errWaitTimeout {
		c.dup.close()
		c.dup = nil
		return nil, err
	}
	return f, nil
}

func (c *winCapturer) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dup != nil {
		c.dup.close()
		c.dup = nil
	}
}

// lost reports errors after which duplicating the desktop again can work:
// a mode change, the secure desktop, a lost or reset GPU.
func lost(err error) bool {
	var hr hresult
	if !errors.As(err, &hr) {
		return false
	}
	switch hr {
	case errAccessLost, errAccessDenied, errNotAvailable, errSessionDisconnect, errDeviceRemoved, errDeviceReset:
		return true
	}
	return false
}

// duplication is one output's duplication on a device of its adapter, and
// the conversion of its desktop into frames.
type duplication struct {
	device, context *com
	dupl            *com
	// width and height are the picture's, even; rotation and scale are the
	// output's, scale bringing an HDR desktop back to SDR.
	width, height int
	rotation      uint32
	scale         float32
	fresh         bool
	// conv converts the desktop into NV12, made for the first one. Without
	// the shader the frames are the desktop itself, in BGRA.
	conv    *converter
	staging []*staging
}

// staging is a frame's copy of the planes, or of a BGRA desktop in luma.
type staging struct {
	luma, chroma *com
	mapped       bool
}

// duplicate duplicates the primary output, the one at the desktop's origin.
func duplicate() (_ *duplication, err error) {
	var factory *com
	if hr := hresult(callProc(createDXGIFactory1, uintptr(unsafe.Pointer(&iidDXGIFactory1)), uintptr(unsafe.Pointer(&factory)))); hr.failed() {
		return nil, fmt.Errorf("capture: CreateDXGIFactory1: %w", hr)
	}
	defer factory.release()
	adapter, output, desc, err := primaryOutput(factory)
	if err != nil {
		return nil, err
	}
	defer adapter.release()
	defer output.release()

	d := &duplication{fresh: true, rotation: desc.rotation}
	defer func() {
		if err != nil {
			d.close()
		}
	}()
	w, h := int(desc.coords.right-desc.coords.left), int(desc.coords.bottom-desc.coords.top)
	d.width, d.height = w&^1, h&^1
	if d.width <= 0 || d.height <= 0 {
		return nil, errors.New("capture: the primary output has no desktop")
	}
	levels := [...]uint32{0xb100, 0xb000} // D3D_FEATURE_LEVEL 11_1 and 11_0
	hr := hresult(callProc(d3d11CreateDevice, uintptr(unsafe.Pointer(adapter)), 0, 0, createBGRASupport,
		uintptr(unsafe.Pointer(&levels[0])), uintptr(len(levels)), sdkVersion,
		uintptr(unsafe.Pointer(&d.device)), 0, uintptr(unsafe.Pointer(&d.context))))
	if hr.failed() {
		return nil, fmt.Errorf("capture: D3D11CreateDevice: %w", hr)
	}
	// With HDR on, only the desktop in scRGB keeps its SDR content's
	// colors; the 8-bit one Windows makes of it is washed out.
	_, shaderErr := compiled()
	if o5, err := output.query(&iidDXGIOutput5); err == nil && shaderErr == nil {
		defer o5.release()
		if o6, err := output.query(&iidDXGIOutput6); err == nil {
			var d1 outputDesc1
			o6.call(output6GetDesc1, uintptr(unsafe.Pointer(&d1)))
			o6.release()
			if d1.colorSpace == colorSpaceHDR10 {
				if d.scale, err = sdrScale(desc.name); err != nil {
					return nil, err
				}
			}
		}
		formats := [...]uint32{formatFP16, formatBGRA}
		if hr := o5.call(output5DuplicateOutput, uintptr(unsafe.Pointer(d.device)), 0, uintptr(len(formats)),
			uintptr(unsafe.Pointer(&formats[0])), uintptr(unsafe.Pointer(&d.dupl))); hr.failed() {
			return nil, fmt.Errorf("capture: DuplicateOutput1: %w", hr)
		}
		return d, nil
	}
	output1, err := output.query(&iidDXGIOutput1)
	if err != nil {
		return nil, fmt.Errorf("capture: IDXGIOutput1: %w", err)
	}
	defer output1.release()
	if hr := output1.call(output1DuplicateOutput, uintptr(unsafe.Pointer(d.device)), uintptr(unsafe.Pointer(&d.dupl))); hr.failed() {
		return nil, fmt.Errorf("capture: DuplicateOutput: %w", hr)
	}
	return d, nil
}

// primaryOutput returns the output at the desktop's origin, its adapter and
// its description.
func primaryOutput(factory *com) (adapter, output *com, desc outputDesc, err error) {
	for i := 0; ; i++ {
		var a *com
		if hr := factory.call(factoryEnumAdapters1, uintptr(i), uintptr(unsafe.Pointer(&a))); hr == errNotFound {
			break
		} else if hr.failed() {
			return nil, nil, desc, fmt.Errorf("capture: EnumAdapters1: %w", hr)
		}
		for j := 0; ; j++ {
			var o *com
			if hr := a.call(adapterEnumOutputs, uintptr(j), uintptr(unsafe.Pointer(&o))); hr.failed() {
				break
			}
			o.call(outputGetDesc, uintptr(unsafe.Pointer(&desc)))
			if desc.attached != 0 && desc.coords.left == 0 && desc.coords.top == 0 {
				return a, o, desc, nil
			}
			o.release()
		}
		a.release()
	}
	return nil, nil, desc, errors.New("capture: no output shows the desktop's origin")
}

// frame waits for the desktop to change and returns it, or the desktop as
// it is on the duplication's first call. mu guards the context for the
// frame's Done.
func (d *duplication) frame(mu *sync.Mutex) (*Frame, error) {
	var info frameInfo
	var res *com
	if hr := d.dupl.call(duplAcquireNextFrame, acquireTimeout, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&res))); hr.failed() {
		if hr == errWaitTimeout && d.fresh {
			return d.screen()
		}
		return nil, hr
	}
	at := time.Now()
	// A frame with no present only moved the pointer, which is not in the
	// picture; a new duplication's first may have no desktop yet.
	if info.lastPresent == 0 {
		res.release()
		d.dupl.call(duplReleaseFrame)
		if d.fresh {
			return d.screen()
		}
		return nil, errWaitTimeout
	}
	st, err := d.copyFrame(res)
	res.release()
	// The copies are queued, so the desktop goes back before they finish.
	d.dupl.call(duplReleaseFrame)
	if err != nil {
		return nil, err
	}
	var y, uv mappedSubresource
	if hr := d.context.call(contextMap, uintptr(unsafe.Pointer(st.luma)), 0, mapRead, 0, uintptr(unsafe.Pointer(&y))); hr.failed() {
		return nil, fmt.Errorf("capture: Map: %w", hr)
	}
	if st.chroma != nil {
		if hr := d.context.call(contextMap, uintptr(unsafe.Pointer(st.chroma)), 0, mapRead, 0, uintptr(unsafe.Pointer(&uv))); hr.failed() {
			d.context.call(contextUnmap, uintptr(unsafe.Pointer(st.luma)), 0)
			return nil, fmt.Errorf("capture: Map: %w", hr)
		}
	}
	st.mapped = true
	d.fresh = false
	ctx := d.context
	release := func() {
		mu.Lock()
		defer mu.Unlock()
		st.unmap(ctx)
	}
	w, h := d.width, d.height
	if st.chroma == nil {
		return NewFrame(codec.Frame{
			Format: codec.BGRA, Width: w, Height: h,
			Data: unsafe.Slice((*byte)(y.data), int(y.rowPitch)*h), Stride: int(y.rowPitch),
		}, at, release), nil
	}
	return NewFrame(codec.Frame{
		Format: codec.NV12, Width: w, Height: h,
		Data: unsafe.Slice((*byte)(y.data), int(y.rowPitch)*h), Stride: int(y.rowPitch),
		UV: unsafe.Slice((*byte)(uv.data), int(uv.rowPitch)*h/2), UVStride: int(uv.rowPitch),
	}, at, release), nil
}

// screen returns GDI's copy of the screen for a new duplication: it may
// send nothing until the desktop changes, and sends nothing while the
// display sleeps, yet a session starts with a picture.
func (d *duplication) screen() (*Frame, error) {
	d.fresh = false
	return screenFrame(d.width, d.height)
}

// copyFrame queues the conversion of the acquired desktop into a staging
// texture and returns it.
func (d *duplication) copyFrame(res *com) (*staging, error) {
	desktop, err := res.query(&iidD3D11Texture2D)
	if err != nil {
		return nil, err
	}
	defer desktop.release()
	if d.conv == nil && d.staging == nil {
		var desc texture2DDesc
		desktop.call(textureGetDesc, uintptr(unsafe.Pointer(&desc)))
		if d.conv, err = newConverter(d.device, desc, d.width, d.height, d.rotation, d.scale); err != nil && desc.format != formatBGRA {
			return nil, err
		}
	}
	st, err := d.free()
	if err != nil {
		return nil, err
	}
	if d.conv == nil {
		d.context.call(contextCopy, uintptr(unsafe.Pointer(st.luma)), uintptr(unsafe.Pointer(desktop)))
		return st, nil
	}
	d.conv.run(d.context, desktop, d.width, d.height)
	d.context.call(contextCopy, uintptr(unsafe.Pointer(st.luma)), uintptr(unsafe.Pointer(d.conv.luma)))
	d.context.call(contextCopy, uintptr(unsafe.Pointer(st.chroma)), uintptr(unsafe.Pointer(d.conv.chroma)))
	return st, nil
}

// free returns a staging texture no frame holds, making one if each does.
func (d *duplication) free() (*staging, error) {
	for _, st := range d.staging {
		if !st.mapped {
			return st, nil
		}
	}
	st := &staging{}
	var err error
	if d.conv == nil {
		// Only an unrotated BGRA desktop comes without the shader.
		st.luma, err = texture(d.device, d.width, d.height, formatBGRA, usageStaging, 0, cpuAccessRead)
	} else if st.luma, err = texture(d.device, d.width, d.height, formatR8, usageStaging, 0, cpuAccessRead); err == nil {
		if st.chroma, err = texture(d.device, d.width/2, d.height/2, formatR8G8, usageStaging, 0, cpuAccessRead); err != nil {
			st.luma.release()
		}
	}
	if err != nil {
		return nil, err
	}
	d.staging = append(d.staging, st)
	return st, nil
}

func (st *staging) unmap(ctx *com) {
	if !st.mapped {
		return
	}
	ctx.call(contextUnmap, uintptr(unsafe.Pointer(st.luma)), 0)
	if st.chroma != nil {
		ctx.call(contextUnmap, uintptr(unsafe.Pointer(st.chroma)), 0)
	}
	st.mapped = false
}

// close releases the duplication; the frames it made must be done.
func (d *duplication) close() {
	for _, st := range d.staging {
		st.unmap(d.context)
		st.luma.release()
		st.chroma.release()
	}
	d.staging = nil
	d.conv.close()
	d.conv = nil
	for _, o := range []**com{&d.dupl, &d.context, &d.device} {
		(*o).release()
		*o = nil
	}
}

// screenFrame copies the primary monitor's w × h pixels with GDI, which
// leaves the cursor out as duplication does.
func screenFrame(w, h int) (*Frame, error) {
	at := time.Now()
	screen, _, _ := getDC.Call(0)
	if screen == 0 {
		return nil, errors.New("capture: GetDC failed")
	}
	defer releaseDC.Call(0, screen)
	mem, _, _ := createCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, errors.New("capture: CreateCompatibleDC failed")
	}
	defer deleteDC.Call(mem)
	header := struct {
		size                        uint32
		width, height               int32
		planes, bitCount            uint16
		compression, sizeImage      uint32
		xPerMeter, yPerMeter        int32
		colorsUsed, colorsImportant uint32
	}{width: int32(w), height: -int32(h), planes: 1, bitCount: 32}
	header.size = uint32(unsafe.Sizeof(header))
	var bits unsafe.Pointer
	dib, _, _ := createDIBSection.Call(screen, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if dib == 0 || bits == nil {
		return nil, errors.New("capture: CreateDIBSection failed")
	}
	old, _, _ := selectObject.Call(mem, dib)
	const srcCopy = 0x00CC0020
	ok, _, err := bitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, 0, 0, srcCopy)
	selectObject.Call(mem, old)
	if ok == 0 {
		deleteObject.Call(dib)
		return nil, fmt.Errorf("capture: BitBlt: %w", err)
	}
	return NewFrame(codec.Frame{
		Format: codec.BGRA, Width: w, Height: h,
		Data: unsafe.Slice((*byte)(bits), w*h*4), Stride: w * 4,
	}, at, func() { deleteObject.Call(dib) }), nil
}

//go:uintptrescapes
func callProc(p *syscall.LazyProc, args ...uintptr) uintptr {
	r, _, _ := p.Call(args...)
	return r
}
