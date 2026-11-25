package capture

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/oneo-me/nsgo-media/codec"
	"github.com/oneo-me/nsgo-remote/internal/macos"
	"github.com/oneo-me/nsgo-remote/server"
)

// ErrPermission reports a server without the Screen Recording permission,
// without which ScreenCaptureKit cannot capture the display.
var ErrPermission = errors.New("capture: macOS blocks screen capture until the app running nsgo-remote, such as the terminal, " +
	"is allowed in System Settings > Privacy & Security > Screen & System Audio Recording; allow it and start nsgo-remote again")

const (
	// kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange ('420v'), NV12 video range.
	pixFmtNV12Video uint32 = 0x34323076
	// kCVPixelFormatType_420YpCbCr8BiPlanarFullRange ('420f'), NV12 full range.
	pixFmtNV12Full uint32 = 0x34323066
	// kCVPixelFormatType_32BGRA ('BGRA').
	pixFmtBGRA uint32 = 0x42475241

	cvLockReadOnly = 1 // kCVPixelBufferLock_ReadOnly
	cfNumberSInt32 = 3 // kCFNumberSInt32Type

	scStreamOutputTypeScreen = 0
	scFrameStatusComplete    = 0

	// scStreamErrorUserDeclined is ScreenCaptureKit's error code when Screen
	// Recording permission is denied or revoked.
	scStreamErrorUserDeclined = -3801

	// modePollInterval is how often Next checks whether the main display's
	// pixel dimensions changed so SCStream can be reconfigured in place.
	modePollInterval = 150 * time.Millisecond
)

// cmTime matches CoreMedia's CMTime layout (24 bytes on 64-bit Darwin).
type cmTime struct {
	value     int64
	timescale int32
	flags     uint32
	epoch     int64
}

var (
	cgPreflightScreenCaptureAccess func() bool
	cgRequestScreenCaptureAccess   func() bool
	cfDictionaryGetValue           func(dict, key uintptr) uintptr

	cmSampleBufferGetImageBuffer           func(sbuf uintptr) uintptr
	cmSampleBufferGetSampleAttachmentsList func(sbuf uintptr, createIfNecessary bool) uintptr

	cvPixelBufferRetain                  func(pb uintptr) uintptr
	cvPixelBufferLockBaseAddress         func(pb uintptr, flags uint64) int32
	cvPixelBufferUnlockBaseAddress       func(pb uintptr, flags uint64) int32
	cvPixelBufferGetWidth                func(pb uintptr) uintptr
	cvPixelBufferGetHeight               func(pb uintptr) uintptr
	cvPixelBufferGetPixelFormatType      func(pb uintptr) uint32
	cvPixelBufferGetBaseAddress          func(pb uintptr) unsafe.Pointer
	cvPixelBufferGetBytesPerRow          func(pb uintptr) uintptr
	cvPixelBufferGetBaseAddressOfPlane   func(pb uintptr, plane uintptr) unsafe.Pointer
	cvPixelBufferGetBytesPerRowOfPlane   func(pb uintptr, plane uintptr) uintptr

	dispatchQueueCreate func(label *byte, attr uintptr) uintptr
	dispatchRelease     func(obj uintptr)

	scStreamFrameInfoStatus uintptr
	cvYCbCrMatrixBT709      uintptr

	delegateClass objc.Class

	selAlloc                 objc.SEL
	selInit                  objc.SEL
	selRelease               objc.SEL
	selRetain                objc.SEL
	selCount                 objc.SEL
	selObjectAtIndex         objc.SEL
	selArray                 objc.SEL
	selDisplays              objc.SEL
	selDisplayID             objc.SEL
	selLocalizedDescription  objc.SEL
	selCode                  objc.SEL
	selUTF8String            objc.SEL
	selRespondsToSelector    objc.SEL
	selGetShareableContent   objc.SEL
	selInitWithDisplay       objc.SEL
	selSetWidth              objc.SEL
	selSetHeight             objc.SEL
	selSetPixelFormat        objc.SEL
	selSetShowsCursor        objc.SEL
	selSetMinFrameInterval   objc.SEL
	selSetQueueDepth         objc.SEL
	selSetCapturesAudio      objc.SEL
	selSetColorMatrix        objc.SEL
	selInitWithFilter        objc.SEL
	selAddStreamOutput       objc.SEL
	selStartCapture          objc.SEL
	selStopCapture           objc.SEL
	selUpdateConfiguration   objc.SEL
	selDidOutputSampleBuffer objc.SEL
	selDidStopWithError      objc.SEL

	loadOnce sync.Once
	loadErr  error
)

var (
	delegatesMu sync.RWMutex
	delegates   = map[objc.ID]*macCapturer{}
)

func load() error {
	loadOnce.Do(func() {
		if loadErr = macos.Load(); loadErr != nil {
			return
		}
		if loadErr = macos.Bind(macos.CoreGraphics, map[string]any{
			"CGPreflightScreenCaptureAccess": &cgPreflightScreenCaptureAccess,
			"CGRequestScreenCaptureAccess":   &cgRequestScreenCaptureAccess,
		}, nil); loadErr != nil {
			return
		}
		cf, err := macos.Open("CoreFoundation")
		if err != nil {
			loadErr = err
			return
		}
		if loadErr = macos.Bind(cf, map[string]any{
			"CFDictionaryGetValue": &cfDictionaryGetValue,
		}, nil); loadErr != nil {
			return
		}
		if _, err := macos.Open("Foundation"); err != nil {
			loadErr = err
			return
		}
		cm, err := macos.Open("CoreMedia")
		if err != nil {
			loadErr = err
			return
		}
		if loadErr = macos.Bind(cm, map[string]any{
			"CMSampleBufferGetImageBuffer":           &cmSampleBufferGetImageBuffer,
			"CMSampleBufferGetSampleAttachmentsArray": &cmSampleBufferGetSampleAttachmentsList,
		}, nil); loadErr != nil {
			return
		}
		cv, err := macos.Open("CoreVideo")
		if err != nil {
			loadErr = err
			return
		}
		if loadErr = macos.Bind(cv, map[string]any{
			"CVPixelBufferRetain":                &cvPixelBufferRetain,
			"CVPixelBufferLockBaseAddress":       &cvPixelBufferLockBaseAddress,
			"CVPixelBufferUnlockBaseAddress":     &cvPixelBufferUnlockBaseAddress,
			"CVPixelBufferGetWidth":              &cvPixelBufferGetWidth,
			"CVPixelBufferGetHeight":             &cvPixelBufferGetHeight,
			"CVPixelBufferGetPixelFormatType":    &cvPixelBufferGetPixelFormatType,
			"CVPixelBufferGetBaseAddress":        &cvPixelBufferGetBaseAddress,
			"CVPixelBufferGetBytesPerRow":        &cvPixelBufferGetBytesPerRow,
			"CVPixelBufferGetBaseAddressOfPlane": &cvPixelBufferGetBaseAddressOfPlane,
			"CVPixelBufferGetBytesPerRowOfPlane": &cvPixelBufferGetBytesPerRowOfPlane,
		}, map[string]*uintptr{
			"kCVImageBufferYCbCrMatrix_ITU_R_709_2": &cvYCbCrMatrixBT709,
		}); loadErr != nil {
			return
		}
		sck, err := macos.Open("ScreenCaptureKit")
		if err != nil {
			loadErr = err
			return
		}
		if loadErr = macos.Bind(sck, nil, map[string]*uintptr{
			"SCStreamFrameInfoStatus": &scStreamFrameInfoStatus,
		}); loadErr != nil {
			return
		}
		libSys, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			loadErr = fmt.Errorf("capture: opening libSystem: %w", err)
			return
		}
		if loadErr = macos.Bind(libSys, map[string]any{
			"dispatch_queue_create": &dispatchQueueCreate,
			"dispatch_release":      &dispatchRelease,
		}, nil); loadErr != nil {
			return
		}

		selAlloc = objc.RegisterName("alloc")
		selInit = objc.RegisterName("init")
		selRelease = objc.RegisterName("release")
		selRetain = objc.RegisterName("retain")
		selCount = objc.RegisterName("count")
		selObjectAtIndex = objc.RegisterName("objectAtIndex:")
		selArray = objc.RegisterName("array")
		selDisplays = objc.RegisterName("displays")
		selDisplayID = objc.RegisterName("displayID")
		selLocalizedDescription = objc.RegisterName("localizedDescription")
		selCode = objc.RegisterName("code")
		selUTF8String = objc.RegisterName("UTF8String")
		selRespondsToSelector = objc.RegisterName("respondsToSelector:")
		selGetShareableContent = objc.RegisterName("getShareableContentExcludingDesktopWindows:onScreenWindowsOnly:completionHandler:")
		selInitWithDisplay = objc.RegisterName("initWithDisplay:excludingWindows:")
		selSetWidth = objc.RegisterName("setWidth:")
		selSetHeight = objc.RegisterName("setHeight:")
		selSetPixelFormat = objc.RegisterName("setPixelFormat:")
		selSetShowsCursor = objc.RegisterName("setShowsCursor:")
		selSetMinFrameInterval = objc.RegisterName("setMinimumFrameInterval:")
		selSetQueueDepth = objc.RegisterName("setQueueDepth:")
		selSetCapturesAudio = objc.RegisterName("setCapturesAudio:")
		selSetColorMatrix = objc.RegisterName("setColorMatrix:")
		selInitWithFilter = objc.RegisterName("initWithFilter:configuration:delegate:")
		selAddStreamOutput = objc.RegisterName("addStreamOutput:type:sampleHandlerQueue:error:")
		selStartCapture = objc.RegisterName("startCaptureWithCompletionHandler:")
		selStopCapture = objc.RegisterName("stopCaptureWithCompletionHandler:")
		selUpdateConfiguration = objc.RegisterName("updateConfiguration:completionHandler:")
		selDidOutputSampleBuffer = objc.RegisterName("stream:didOutputSampleBuffer:ofType:")
		selDidStopWithError = objc.RegisterName("stream:didStopWithError:")

		var protos []*objc.Protocol
		if p := objc.GetProtocol("SCStreamOutput"); p != nil {
			protos = append(protos, p)
		}
		if p := objc.GetProtocol("SCStreamDelegate"); p != nil {
			protos = append(protos, p)
		}
		cls, err := objc.RegisterClass(
			"NSGoRemoteStreamOutput",
			objc.GetClass("NSObject"),
			protos,
			nil,
			[]objc.MethodDef{
				{Cmd: selDidOutputSampleBuffer, Fn: onSampleBuffer},
				{Cmd: selDidStopWithError, Fn: onStreamStopped},
			},
		)
		if err != nil {
			loadErr = fmt.Errorf("capture: registering ScreenCaptureKit delegate: %w", err)
			return
		}
		delegateClass = cls
	})
	return loadErr
}

type macCapturer struct {
	mu            sync.Mutex
	stream        objc.ID
	delegate      objc.ID
	queue         uintptr
	dispID        uint32
	width         int
	height        int
	running       bool
	lastModeCheck time.Time

	latest   *Frame
	streamEr error
	ready    chan struct{}
}

// New returns the macOS ScreenCaptureKit capturer, asking for Screen
// Recording permission when the process lacks it.
func New() (server.Capturer, error) {
	if err := load(); err != nil {
		return nil, err
	}
	if !cgPreflightScreenCaptureAccess() && !cgRequestScreenCaptureAccess() {
		return nil, ErrPermission
	}
	return &macCapturer{ready: make(chan struct{}, 1)}, nil
}

// Next returns the newest captured frame since the previous call, waiting
// until the display changes or ctx is done. It starts ScreenCaptureKit on
// the first call of a session and stops it when ctx is done.
func (c *macCapturer) Next(ctx context.Context) (server.Frame, error) {
	if err := ctx.Err(); err != nil {
		c.stop()
		return nil, err
	}
	if err := c.ensureStarted(ctx); err != nil {
		return nil, err
	}

	ticker := time.NewTicker(modePollInterval)
	defer ticker.Stop()

	for {
		c.mu.Lock()
		f := c.latest
		c.latest = nil
		err := c.streamEr
		c.mu.Unlock()

		if f != nil {
			if time.Since(c.lastModeCheck) >= modePollInterval {
				c.maybeReconfigure(ctx)
			}
			return f, nil
		}
		if err != nil {
			c.stop()
			return nil, err
		}

		select {
		case <-c.ready:
		case <-ticker.C:
			c.maybeReconfigure(ctx)
		case <-ctx.Done():
			c.stop()
			return nil, ctx.Err()
		}
	}
}

func (c *macCapturer) ensureStarted(ctx context.Context) error {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()

	dispID := macos.CGMainDisplayID()
	scDisp, err := findSCDisplay(ctx, dispID)
	if err != nil {
		return err
	}
	defer objc.Send[struct{}](scDisp, selRelease)

	w, h := evenPixelSize(dispID)
	if w <= 0 || h <= 0 {
		return errors.New("capture: main display has no active pixel mode")
	}

	emptyArr := objc.Send[objc.ID](objc.ID(objc.GetClass("NSArray")), selArray)
	filter := objc.Send[objc.ID](objc.ID(objc.GetClass("SCContentFilter")), selAlloc)
	filter = objc.Send[objc.ID](filter, selInitWithDisplay, scDisp, emptyArr)
	if filter == 0 {
		return errors.New("capture: failed to create SCContentFilter")
	}
	defer objc.Send[struct{}](filter, selRelease)

	cfg := makeStreamConfig(w, h)
	defer objc.Send[struct{}](cfg, selRelease)

	del := objc.Send[objc.ID](objc.ID(delegateClass), selAlloc)
	del = objc.Send[objc.ID](del, selInit)

	delegatesMu.Lock()
	delegates[del] = c
	delegatesMu.Unlock()

	stream := objc.Send[objc.ID](objc.ID(objc.GetClass("SCStream")), selAlloc)
	stream = objc.Send[objc.ID](stream, selInitWithFilter, filter, cfg, del)
	if stream == 0 {
		unregisterDelegate(del)
		objc.Send[struct{}](del, selRelease)
		return errors.New("capture: failed to create SCStream")
	}

	label := []byte("dev.nsgo.remote.capture\x00")
	queue := dispatchQueueCreate(&label[0], 0)

	var nsErr objc.ID
	ok := objc.Send[bool](stream, selAddStreamOutput, del, scStreamOutputTypeScreen, queue, &nsErr)
	if !ok {
		err := nsError(nsErr, "addStreamOutput")
		objc.Send[struct{}](stream, selRelease)
		dispatchRelease(queue)
		unregisterDelegate(del)
		objc.Send[struct{}](del, selRelease)
		return err
	}

	if err := callWithErrorBlock(ctx, func(blk objc.Block) {
		objc.Send[struct{}](stream, selStartCapture, blk)
	}); err != nil {
		objc.Send[struct{}](stream, selRelease)
		dispatchRelease(queue)
		unregisterDelegate(del)
		objc.Send[struct{}](del, selRelease)
		return err
	}

	c.mu.Lock()
	c.stream = stream
	c.delegate = del
	c.queue = queue
	c.dispID = dispID
	c.width = w
	c.height = h
	c.streamEr = nil
	c.running = true
	c.mu.Unlock()
	return nil
}

func (c *macCapturer) stop() {
	c.mu.Lock()
	if !c.running {
		if c.latest != nil {
			c.latest.Done()
			c.latest = nil
		}
		c.mu.Unlock()
		return
	}
	stream := c.stream
	del := c.delegate
	queue := c.queue
	latest := c.latest
	c.stream = 0
	c.delegate = 0
	c.queue = 0
	c.latest = nil
	c.streamEr = nil
	c.running = false
	c.mu.Unlock()

	if latest != nil {
		latest.Done()
	}

	unregisterDelegate(del)

	if stream != 0 {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = callWithErrorBlock(stopCtx, func(blk objc.Block) {
			objc.Send[struct{}](stream, selStopCapture, blk)
		})
		cancel()
		objc.Send[struct{}](stream, selRelease)
	}
	if queue != 0 {
		dispatchRelease(queue)
	}
	if del != 0 {
		objc.Send[struct{}](del, selRelease)
	}
}

// maybeReconfigure updates SCStream's output dimensions when the main
// display's mode changes, without restarting the session.
func (c *macCapturer) maybeReconfigure(ctx context.Context) {
	c.mu.Lock()
	if !c.running || c.stream == 0 {
		c.mu.Unlock()
		return
	}
	c.lastModeCheck = time.Now()
	dispID := c.dispID
	curW, curH := c.width, c.height
	stream := c.stream
	c.mu.Unlock()

	w, h := evenPixelSize(dispID)
	if w <= 0 || h <= 0 || (w == curW && h == curH) {
		return
	}

	cfg := makeStreamConfig(w, h)
	defer objc.Send[struct{}](cfg, selRelease)

	if err := callWithErrorBlock(ctx, func(blk objc.Block) {
		objc.Send[struct{}](stream, selUpdateConfiguration, cfg, blk)
	}); err != nil {
		return
	}

	c.mu.Lock()
	if c.running && c.stream == stream {
		c.width = w
		c.height = h
	}
	c.mu.Unlock()
}

func evenPixelSize(displayID uint32) (int, int) {
	w, h := macos.PixelSize(displayID)
	return w &^ 1, h &^ 1
}

func makeStreamConfig(w, h int) objc.ID {
	cfg := objc.Send[objc.ID](objc.ID(objc.GetClass("SCStreamConfiguration")), selAlloc)
	cfg = objc.Send[objc.ID](cfg, selInit)
	objc.Send[struct{}](cfg, selSetWidth, uint(w))
	objc.Send[struct{}](cfg, selSetHeight, uint(h))
	objc.Send[struct{}](cfg, selSetPixelFormat, pixFmtNV12Video)
	objc.Send[struct{}](cfg, selSetShowsCursor, false)
	objc.Send[struct{}](cfg, selSetQueueDepth, int(3))
	objc.Send[struct{}](cfg, selSetMinFrameInterval, cmTime{value: 1, timescale: 60, flags: 1})
	if objc.Send[bool](cfg, selRespondsToSelector, selSetCapturesAudio) {
		objc.Send[struct{}](cfg, selSetCapturesAudio, false)
	}
	if cvYCbCrMatrixBT709 != 0 && objc.Send[bool](cfg, selRespondsToSelector, selSetColorMatrix) {
		objc.Send[struct{}](cfg, selSetColorMatrix, objc.ID(cvYCbCrMatrixBT709))
	}
	return cfg
}

func findSCDisplay(ctx context.Context, targetID uint32) (objc.ID, error) {
	type result struct {
		disp objc.ID
		err  error
	}
	ch := make(chan result, 1)
	blk := objc.NewBlock(func(_ objc.Block, content, errObj objc.ID) {
		if errObj != 0 {
			ch <- result{err: nsError(errObj, "SCShareableContent")}
			return
		}
		if content == 0 {
			ch <- result{err: errors.New("capture: SCShareableContent returned nil")}
			return
		}
		displays := objc.Send[objc.ID](content, selDisplays)
		n := objc.Send[uint](displays, selCount)
		if n == 0 {
			ch <- result{err: errors.New("capture: ScreenCaptureKit found no displays")}
			return
		}
		var chosen objc.ID
		for i := range n {
			d := objc.Send[objc.ID](displays, selObjectAtIndex, i)
			if objc.Send[uint32](d, selDisplayID) == targetID {
				chosen = d
				break
			}
		}
		if chosen == 0 {
			chosen = objc.Send[objc.ID](displays, selObjectAtIndex, uint(0))
		}
		objc.Send[objc.ID](chosen, selRetain)
		ch <- result{disp: chosen}
	})
	defer blk.Release()

	objc.Send[struct{}](objc.ID(objc.GetClass("SCShareableContent")), selGetShareableContent, false, true, blk)

	select {
	case r := <-ch:
		return r.disp, r.err
	case <-ctx.Done():
		// Wait briefly so the block is not released while ScreenCaptureKit
		// is still invoking it.
		select {
		case r := <-ch:
			if r.disp != 0 {
				objc.Send[struct{}](r.disp, selRelease)
			}
		case <-time.After(2 * time.Second):
		}
		return 0, ctx.Err()
	}
}

func callWithErrorBlock(ctx context.Context, invoke func(objc.Block)) error {
	ch := make(chan error, 1)
	blk := objc.NewBlock(func(_ objc.Block, errObj objc.ID) {
		if errObj != 0 {
			ch <- nsError(errObj, "SCStream")
			return
		}
		ch <- nil
	})
	defer blk.Release()

	invoke(blk)

	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
		}
		return ctx.Err()
	}
}

func nsError(errObj objc.ID, op string) error {
	if errObj == 0 {
		return fmt.Errorf("capture: %s failed", op)
	}
	code := objc.Send[int](errObj, selCode)
	if code == scStreamErrorUserDeclined {
		return ErrPermission
	}
	desc := objc.Send[objc.ID](errObj, selLocalizedDescription)
	if desc != 0 {
		if cstr := objc.Send[*byte](desc, selUTF8String); cstr != nil {
			return fmt.Errorf("capture: %s: %s (code %d)", op, cString(cstr), code)
		}
	}
	return fmt.Errorf("capture: %s failed (code %d)", op, code)
}

func cString(p *byte) string {
	var n int
	for *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(p, n))
}

func unregisterDelegate(del objc.ID) {
	if del == 0 {
		return
	}
	delegatesMu.Lock()
	delete(delegates, del)
	delegatesMu.Unlock()
}

func onSampleBuffer(self objc.ID, _ objc.SEL, _ objc.ID, sampleBuffer uintptr, outputType int) {
	if outputType != scStreamOutputTypeScreen || sampleBuffer == 0 {
		return
	}
	if !isCompleteFrame(sampleBuffer) {
		return
	}
	pb := cmSampleBufferGetImageBuffer(sampleBuffer)
	if pb == 0 {
		return
	}

	delegatesMu.RLock()
	c := delegates[self]
	delegatesMu.RUnlock()
	if c == nil {
		return
	}

	frame := wrapPixelBuffer(pb, time.Now())
	if frame == nil {
		return
	}

	c.mu.Lock()
	if !c.running {
		c.mu.Unlock()
		frame.Done()
		return
	}
	old := c.latest
	c.latest = frame
	c.mu.Unlock()

	if old != nil {
		old.Done()
	}
	select {
	case c.ready <- struct{}{}:
	default:
	}
}

func onStreamStopped(self objc.ID, _ objc.SEL, _ objc.ID, errObj objc.ID) {
	delegatesMu.RLock()
	c := delegates[self]
	delegatesMu.RUnlock()
	if c == nil {
		return
	}
	err := nsError(errObj, "stream stopped")
	c.mu.Lock()
	if c.running && c.streamEr == nil {
		c.streamEr = err
	}
	c.mu.Unlock()
	select {
	case c.ready <- struct{}{}:
	default:
	}
}

func isCompleteFrame(sampleBuffer uintptr) bool {
	attachments := cmSampleBufferGetSampleAttachmentsList(sampleBuffer, false)
	if attachments == 0 || macos.CFArrayGetCount(attachments) == 0 {
		return true
	}
	dict := macos.CFArrayGetValueAtIndex(attachments, 0)
	if dict == 0 || scStreamFrameInfoStatus == 0 {
		return true
	}
	num := cfDictionaryGetValue(dict, scStreamFrameInfoStatus)
	if num == 0 {
		return true
	}
	var status int32
	if !macos.CFNumberGetValue(num, cfNumberSInt32, unsafe.Pointer(&status)) {
		return true
	}
	return status == scFrameStatusComplete
}

func wrapPixelBuffer(pb uintptr, at time.Time) *Frame {
	w := int(cvPixelBufferGetWidth(pb)) &^ 1
	h := int(cvPixelBufferGetHeight(pb)) &^ 1
	if w <= 0 || h <= 0 {
		return nil
	}
	fmtType := cvPixelBufferGetPixelFormatType(pb)
	cvPixelBufferRetain(pb)
	if cvPixelBufferLockBaseAddress(pb, cvLockReadOnly) != 0 {
		macos.CFRelease(pb)
		return nil
	}
	release := func() {
		cvPixelBufferUnlockBaseAddress(pb, cvLockReadOnly)
		macos.CFRelease(pb)
	}

	switch fmtType {
	case pixFmtNV12Video, pixFmtNV12Full:
		yBase := cvPixelBufferGetBaseAddressOfPlane(pb, 0)
		yStride := int(cvPixelBufferGetBytesPerRowOfPlane(pb, 0))
		uvBase := cvPixelBufferGetBaseAddressOfPlane(pb, 1)
		uvStride := int(cvPixelBufferGetBytesPerRowOfPlane(pb, 1))
		if yBase == nil || uvBase == nil || yStride < w || uvStride < w {
			release()
			return nil
		}
		return NewFrame(codec.Frame{
			Format:   codec.NV12,
			Width:    w,
			Height:   h,
			Data:     unsafe.Slice((*byte)(yBase), yStride*h),
			Stride:   yStride,
			UV:       unsafe.Slice((*byte)(uvBase), uvStride*(h/2)),
			UVStride: uvStride,
		}, at, release)

	case pixFmtBGRA:
		base := cvPixelBufferGetBaseAddress(pb)
		stride := int(cvPixelBufferGetBytesPerRow(pb))
		if base == nil || stride < w*4 {
			release()
			return nil
		}
		return NewFrame(codec.Frame{
			Format: codec.BGRA,
			Width:  w,
			Height: h,
			Data:   unsafe.Slice((*byte)(base), stride*h),
			Stride: stride,
		}, at, release)

	default:
		release()
		return nil
	}
}
