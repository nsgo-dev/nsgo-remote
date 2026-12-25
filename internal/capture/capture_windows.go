package capture

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/windows"
	"github.com/nsgo-dev/nsgo-remote/server"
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
	// gdiFrameInterval caps GDI fallback capture on secure desktops at ~30 fps.
	gdiFrameInterval = 33 * time.Millisecond
	// retryInterval is how long Next waits to duplicate the desktop again
	// after Windows took it away, as for a mode change or the secure desktop.
	retryInterval = 100 * time.Millisecond
	// desktopCheckInterval bounds how often capture polls for desktop switches
	// (Default <-> Winlogon <-> Screen-saver) during idle timeouts or GDI fallback.
	desktopCheckInterval = 250 * time.Millisecond
	// dxgiRetryInterval is how often GDI fallback retries DXGI Desktop
	// Duplication so returning to Default restores hardware capture seamlessly.
	dxgiRetryInterval = 500 * time.Millisecond
)

// frameSource is an active DXGI duplication; mocked in unit tests.
type frameSource interface {
	frame(mu *sync.Mutex) (*Frame, error)
	close()
}

// winCapturer duplicates the primary monitor's desktop with DXGI Desktop
// Duplication, which leaves the cursor out of the picture, and converts it
// to NV12 on the GPU with a compute shader. On secure desktops where DXGI
// DuplicateOutput is unavailable, it falls back to GDI capture on the active
// input desktop while periodically retrying DXGI.
type winCapturer struct {
	// display is the ID of the display captured, as display.List names it,
	// the primary one for "".
	display string
	// mu serializes the immediate context between Next and frames' Done.
	mu   sync.Mutex
	dup  frameSource
	last time.Time

	worker       *windows.DesktopThread
	started      bool
	gdiFallback  bool
	dupDelivered bool
	// still is whether the screen shows the last frame Next returned; it no
	// longer does once the duplication is lost.
	still         atomic.Bool
	lastDeskCheck time.Time
	nextDXGIRetry time.Time

	// Hooks for unit tests; nil uses the Win32 and DXGI calls.
	attachDesktopFn func() (string, bool, error)
	wakeDisplayFn   func()
	duplicateFn     func() (frameSource, error)
	screenSizeFn    func() (int, int)
	gdiFrameFn      func(w, h int) (*Frame, error)
	nowFn           func() time.Time
	minInterval     time.Duration
	gdiInterval     time.Duration
	retryDelay      time.Duration
	deskCheckDelay  time.Duration
	dxgiRetryDelay  time.Duration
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

// NewDisplay returns the capturer of display id, as display.List names it,
// the primary display for "".
func NewDisplay(id string) (server.Capturer, error) {
	c, err := New()
	if err != nil {
		return nil, err
	}
	c.(*winCapturer).display = id
	return c, nil
}

// target returns the GDI device of the display captured, "" for the
// primary one, and its bounds on the desktop.
func (c *winCapturer) target() (device string, x, y, w, h int) {
	if c.display != "" {
		list, err := display.List()
		if i := display.Find(list, c.display); err == nil && i >= 0 && !list[i].Primary {
			d := list[i]
			return d.Device, int(d.Bounds.X), int(d.Bounds.Y), d.Width, d.Height
		}
	}
	w, h = c.screenSize()
	return "", 0, 0, w, h
}

func (c *winCapturer) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *winCapturer) frameInterval() time.Duration {
	if c.gdiFallback {
		if c.gdiInterval > 0 {
			return c.gdiInterval
		}
		return gdiFrameInterval
	}
	if c.minInterval > 0 {
		return c.minInterval
	}
	return minFrameInterval
}

func (c *winCapturer) retryInterval() time.Duration {
	if c.retryDelay > 0 {
		return c.retryDelay
	}
	return retryInterval
}

func (c *winCapturer) desktopCheckInterval() time.Duration {
	if c.deskCheckDelay > 0 {
		return c.deskCheckDelay
	}
	return desktopCheckInterval
}

func (c *winCapturer) dxgiRetryInterval() time.Duration {
	if c.dxgiRetryDelay > 0 {
		return c.dxgiRetryDelay
	}
	return dxgiRetryInterval
}

func (c *winCapturer) attachDesktop() (string, bool, error) {
	if c.attachDesktopFn != nil {
		return c.attachDesktopFn()
	}
	return windows.AttachInputDesktop()
}

func (c *winCapturer) wakeDisplay() {
	if c.wakeDisplayFn != nil {
		c.wakeDisplayFn()
		return
	}
	windows.WakeDisplay()
}

func (c *winCapturer) openDuplicate() (frameSource, error) {
	if c.duplicateFn != nil {
		return c.duplicateFn()
	}
	device, _, _, _, _ := c.target()
	return duplicate(device)
}

func (c *winCapturer) screenSize() (int, int) {
	if c.screenSizeFn != nil {
		return c.screenSizeFn()
	}
	return windows.ScreenSize()
}

func (c *winCapturer) gdiFrame(x, y, w, h int) (*Frame, error) {
	if c.gdiFrameFn != nil {
		return c.gdiFrameFn(w, h)
	}
	return screenFrame(x, y, w, h)
}

// Still reports whether the screen still shows the last frame, which ends
// without another as Windows locks, where the host may not capture the secure
// desktop.
func (c *winCapturer) Still() bool { return c.still.Load() }

// Next returns the desktop once it changes, at most about 60 times a
// second (or ~30 fps in GDI fallback), waiting until ctx is done. It
// duplicates the desktop on the first call of a session, follows active
// desktop switches (Default, Winlogon, Screen-saver) on a dedicated OS
// thread, and releases the duplication and thread when ctx is done.
func (c *winCapturer) Next(ctx context.Context) (server.Frame, error) {
	if err := ctx.Err(); err != nil {
		c.stop()
		return nil, err
	}
	if !c.last.IsZero() {
		if wait := c.frameInterval() - c.now().Sub(c.last); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				c.stop()
				return nil, ctx.Err()
			}
		}
	}
	if !c.started {
		c.worker = windows.NewDesktopThread()
		c.worker.Do(func() {
			c.wakeDisplay()
			_, _, _ = c.attachDesktop()
			c.lastDeskCheck = c.now()
		})
		c.started = true
	}
	for {
		if err := ctx.Err(); err != nil {
			c.stop()
			return nil, err
		}
		var (
			f     *Frame
			delay time.Duration
			err   error
		)
		c.worker.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			f, delay, err = c.step()
			c.still.Store(f != nil || c.dup != nil && c.still.Load())
		})
		if f != nil {
			if c.nowFn != nil {
				c.last = c.now()
			} else {
				c.last = f.CapturedAt
			}
			return f, nil
		}
		if err != nil {
			c.stop()
			return nil, err
		}
		if delay > 0 {
			t := time.NewTimer(delay)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				c.stop()
				return nil, ctx.Err()
			}
		}
	}
}

// step runs one capture iteration on the locked OS thread with c.mu held.
func (c *winCapturer) step() (*Frame, time.Duration, error) {
	if c.dup != nil {
		f, err := c.dup.frame(&c.mu)
		if f != nil {
			c.dupDelivered = true
			return f, 0, nil
		}
		if err == nil || err == errWaitTimeout {
			now := c.now()
			if now.Sub(c.lastDeskCheck) >= c.desktopCheckInterval() {
				c.lastDeskCheck = now
				if _, changed, _ := c.attachDesktop(); changed {
					c.dup.close()
					c.dup = nil
					c.dupDelivered = false
				}
			}
			return nil, 0, nil
		}
		c.dup.close()
		c.dup = nil
		delivered := c.dupDelivered
		c.dupDelivered = false
		if !lost(err) {
			return nil, 0, err
		}
		c.lastDeskCheck = c.now()
		_, changed, _ := c.attachDesktop()
		if !delivered {
			// This duplication lost access before producing any frame; fall
			// back to GDI on the attached desktop instead of looping on DXGI.
			c.gdiFallback = true
			c.nextDXGIRetry = c.now().Add(c.dxgiRetryInterval())
			return c.stepGDI()
		}
		if changed {
			// Desktop switched: recreate immediately without waiting.
			return nil, 0, nil
		}
		return nil, c.retryInterval(), nil
	}

	now := c.now()
	deskChanged := false
	if !c.gdiFallback || now.Sub(c.lastDeskCheck) >= c.desktopCheckInterval() {
		c.lastDeskCheck = now
		_, deskChanged, _ = c.attachDesktop()
	}

	if !c.gdiFallback || deskChanged || !now.Before(c.nextDXGIRetry) {
		f, delay, err, fellBack := c.tryDXGI(deskChanged)
		if !fellBack {
			return f, delay, err
		}
	}

	return c.stepGDI()
}

// stepGDI captures a frame with GDI on the attached input desktop.
func (c *winCapturer) stepGDI() (*Frame, time.Duration, error) {
	_, x, y, w, h := c.target()
	w, h = w&^1, h&^1
	if w > 0 && h > 0 {
		if f, err := c.gdiFrame(x, y, w, h); err == nil && f != nil {
			return f, 0, nil
		}
	}
	// BitBlt can fail transiently mid desktop switch (e.g. ERROR_INVALID_HANDLE);
	// re-attach so the next step immediately follows the new desktop.
	c.lastDeskCheck = c.now()
	if _, changed, _ := c.attachDesktop(); changed {
		c.nextDXGIRetry = time.Time{}
		return nil, 0, nil
	}
	return nil, c.retryInterval(), nil
}

// tryDXGI attempts to open a DXGI duplication and acquire its first frame.
// When DuplicateOutput or its first AcquireNextFrame fails with a recoverable
// error (such as E_ACCESSDENIED, DXGI_ERROR_UNSUPPORTED, DXGI_ERROR_INVALID_CALL
// or DXGI_ERROR_ACCESS_LOST on a secure desktop), it re-attaches the active
// desktop, enables GDI fallback and returns fellBack == true.
func (c *winCapturer) tryDXGI(deskChanged bool) (f *Frame, delay time.Duration, err error, fellBack bool) {
	d, derr := c.openDuplicate()
	if derr != nil {
		if !lost(derr) {
			return nil, 0, derr, false
		}
		if !deskChanged {
			c.lastDeskCheck = c.now()
			if _, changed, _ := c.attachDesktop(); changed {
				if d2, derr2 := c.openDuplicate(); derr2 == nil {
					d, derr = d2, nil
				} else if !lost(derr2) {
					return nil, 0, derr2, false
				}
			}
		}
		if derr != nil {
			c.gdiFallback = true
			c.nextDXGIRetry = c.now().Add(c.dxgiRetryInterval())
			return nil, 0, nil, true
		}
	}
	c.dup = d
	c.dupDelivered = false
	c.gdiFallback = false
	f, ferr := c.dup.frame(&c.mu)
	if f != nil {
		c.dupDelivered = true
		return f, 0, nil, false
	}
	if ferr == nil || ferr == errWaitTimeout {
		return nil, 0, nil, false
	}
	c.dup.close()
	c.dup = nil
	if !lost(ferr) {
		return nil, 0, ferr, false
	}
	c.lastDeskCheck = c.now()
	_, _, _ = c.attachDesktop()
	c.gdiFallback = true
	c.nextDXGIRetry = c.now().Add(c.dxgiRetryInterval())
	return nil, 0, nil, true
}

func (c *winCapturer) stop() {
	if c.worker != nil {
		c.worker.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.dup != nil {
				c.dup.close()
				c.dup = nil
			}
		})
		c.worker.Stop()
		c.worker = nil
	} else {
		c.mu.Lock()
		if c.dup != nil {
			c.dup.close()
			c.dup = nil
		}
		c.mu.Unlock()
	}
	c.started = false
	c.gdiFallback = false
	c.dupDelivered = false
	c.last = time.Time{}
	c.lastDeskCheck = time.Time{}
	c.nextDXGIRetry = time.Time{}
}

// lost reports errors after which duplicating the desktop again can work:
// a mode change, the secure desktop, a desktop transition, or a lost or reset GPU.
func lost(err error) bool {
	var hr hresult
	if !errors.As(err, &hr) {
		return false
	}
	switch hr {
	case errInvalidCall, errAccessLost, errAccessDenied, errUnsupported, errNotAvailable, errSessionDisconnect, errDeviceRemoved, errDeviceReset:
		return true
	}
	return false
}

// duplication is one output's duplication on a device of its adapter, and
// the conversion of its desktop into frames.
type duplication struct {
	device, context *com
	dupl            *com
	// width and height are the picture's, even, at x, y of the desktop;
	// rotation and scale are the output's, scale bringing an HDR desktop
	// back to SDR.
	width, height int
	x, y          int
	rotation      uint32
	scale         float32
	fresh         bool
	// screenFn overrides screenFrame in unit tests.
	screenFn func(w, h int) (*Frame, error)
	// conv converts the desktop into NV12, made for the first one. Without
	// the shader the frames are the desktop itself, in BGRA.
	conv    *converter
	staging []*staging
}

// staging is a frame's copy of the planes, or of a BGRA desktop in luma. One
// a frame still holds as its duplication closes is orphaned: it goes, with
// its reference to the context, once the frame is done.
type staging struct {
	luma, chroma *com
	mapped       bool
	orphaned     bool
}

// duplicate duplicates the output of GDI device, the primary one at the
// desktop's origin for "".
func duplicate(device string) (_ *duplication, err error) {
	var factory *com
	if hr := hresult(callProc(createDXGIFactory1, uintptr(unsafe.Pointer(&iidDXGIFactory1)), uintptr(unsafe.Pointer(&factory)))); hr.failed() {
		return nil, fmt.Errorf("capture: CreateDXGIFactory1: %w", hr)
	}
	defer factory.release()
	adapter, output, desc, err := findOutput(factory, device)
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
	d.x, d.y = int(desc.coords.left), int(desc.coords.top)
	if d.width <= 0 || d.height <= 0 {
		return nil, errors.New("capture: the output has no desktop")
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
		hr := o5.call(output5DuplicateOutput, uintptr(unsafe.Pointer(d.device)), 0, uintptr(len(formats)),
			uintptr(unsafe.Pointer(&formats[0])), uintptr(unsafe.Pointer(&d.dupl)))
		if !hr.failed() {
			return d, nil
		}
		if hr != errUnsupported && hr != errInvalidCall && hr != errInvalidArg {
			return nil, fmt.Errorf("capture: DuplicateOutput1: %w", hr)
		}
		d.scale = 0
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

// findOutput returns the output of GDI device, the one at the desktop's
// origin for "", its adapter and its description.
func findOutput(factory *com, device string) (adapter, output *com, desc outputDesc, err error) {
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
			if desc.attached == 0 {
				o.release()
				continue
			}
			if device == "" && desc.coords.left == 0 && desc.coords.top == 0 ||
				device != "" && strings.EqualFold(syscall.UTF16ToString(desc.name[:]), device) {
				return a, o, desc, nil
			}
			o.release()
		}
		a.release()
	}
	if device != "" {
		return nil, nil, desc, fmt.Errorf("capture: no output is %s", device)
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
		if st.orphaned {
			st.release()
			ctx.release()
		}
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
// display sleeps, yet a session starts with a picture. Transient GDI errors
// mid desktop switch are treated as a timeout so the capture loop can
// re-attach the active desktop and retry instead of ending the session.
func (d *duplication) screen() (*Frame, error) {
	fn := d.screenFn
	if fn == nil {
		fn = func(w, h int) (*Frame, error) { return screenFrame(d.x, d.y, w, h) }
	}
	f, err := fn(d.width, d.height)
	if err != nil {
		return nil, errWaitTimeout
	}
	d.fresh = false
	return f, nil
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

func (st *staging) release() {
	st.luma.release()
	st.chroma.release()
}

// close releases the duplication but for what frames not yet done still read.
func (d *duplication) close() {
	for _, st := range d.staging {
		if st.mapped {
			st.orphaned = true
			d.context.addRef()
		} else {
			st.release()
		}
	}
	d.staging = nil
	d.conv.close()
	d.conv = nil
	for _, o := range []**com{&d.dupl, &d.context, &d.device} {
		(*o).release()
		*o = nil
	}
}

// screenFrame copies the desktop's w × h pixels at x, y with GDI, which
// leaves the cursor out as duplication does.
func screenFrame(x, y, w, h int) (*Frame, error) {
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
	ok, _, err := bitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, uintptr(x), uintptr(y), srcCopy)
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
