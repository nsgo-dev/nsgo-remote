package capture

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
	"github.com/nsgo-dev/nsgo-remote/internal/rfb"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// ErrPermission reports a server without the Screen Recording permission,
// without which ScreenCaptureKit cannot capture the display.
var ErrPermission = errors.New("capture: macOS blocks screen capture until NSGo Remote, or the terminal running it, " +
	"is allowed in System Settings > Privacy & Security > Screen & System Audio Recording; allow it and start it again")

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

	// modePollInterval is how often Next checks whether the display's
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
	cgWindowListCopyWindowInfo     func(option, relativeTo uint32) uintptr
	cfDictionaryGetValue           func(dict, key uintptr) uintptr

	cmSampleBufferGetImageBuffer           func(sbuf uintptr) uintptr
	cmSampleBufferGetSampleAttachmentsList func(sbuf uintptr, createIfNecessary bool) uintptr

	cvPixelBufferRetain                func(pb uintptr) uintptr
	cvPixelBufferLockBaseAddress       func(pb uintptr, flags uint64) int32
	cvPixelBufferUnlockBaseAddress     func(pb uintptr, flags uint64) int32
	cvPixelBufferGetWidth              func(pb uintptr) uintptr
	cvPixelBufferGetHeight             func(pb uintptr) uintptr
	cvPixelBufferGetPixelFormatType    func(pb uintptr) uint32
	cvPixelBufferGetBaseAddress        func(pb uintptr) unsafe.Pointer
	cvPixelBufferGetBytesPerRow        func(pb uintptr) uintptr
	cvPixelBufferGetBaseAddressOfPlane func(pb uintptr, plane uintptr) unsafe.Pointer
	cvPixelBufferGetBytesPerRowOfPlane func(pb uintptr, plane uintptr) uintptr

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
	selUpdateFilter          objc.SEL
	selWindows               objc.SEL
	selWindowID              objc.SEL
	selAddObject             objc.SEL
	selSetSourceRect         objc.SEL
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
			"CGWindowListCopyWindowInfo":     &cgWindowListCopyWindowInfo,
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
			"CMSampleBufferGetImageBuffer":            &cmSampleBufferGetImageBuffer,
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
		selUpdateFilter = objc.RegisterName("updateContentFilter:completionHandler:")
		selWindows = objc.RegisterName("windows")
		selWindowID = objc.RegisterName("windowID")
		selAddObject = objc.RegisterName("addObject:")
		selSetSourceRect = objc.RegisterName("setSourceRect:")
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
	// display is the UUID of the display captured, the main one for "".
	display string
	// patch, when set, is the only part of display id captured, for Patch.
	patch         *patch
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

	bridge *rfb.Bridge
	// showedLock is whether the last frame Next returned is the locked
	// screen's.
	showedLock  atomic.Bool
	lockPoll    time.Duration // 0 uses modePollInterval
	permChecked bool

	// Hooks for unit tests; nil uses ScreenCaptureKit.
	checkPermissionFn func() bool
	nativeStartFn     func(ctx context.Context) error
	nativeNextFn      func(ctx context.Context) (*Frame, error)
	nativeStopFn      func()
}

var _ server.AuthAware = (*macCapturer)(nil)

// New returns the macOS ScreenCaptureKit capturer, asking for Screen
// Recording permission when the process lacks it.
func New() (server.Capturer, error) {
	return NewWithBridge(nil)
}

// NewWithBridge returns the macOS ScreenCaptureKit capturer paired with a
// shared loopback RFB bridge used while the macOS screen is locked. When the
// screen is already locked (or at the Login Window), the Screen Recording TCC
// check is deferred until the first unlocked native capture.
func NewWithBridge(bridge *rfb.Bridge) (server.Capturer, error) {
	if err := load(); err != nil {
		return nil, err
	}
	return newCapturerWithBridge(bridge, nil)
}

// NewDisplay returns the capturer of display id, by its UUID or the main
// display for "", with bridge for the locked screen when set.
func NewDisplay(bridge *rfb.Bridge, id string) (server.Capturer, error) {
	if err := load(); err != nil {
		return nil, err
	}
	c, err := newCapturerWithBridge(bridge, nil)
	if err != nil {
		return nil, err
	}
	c.display = id
	return c, nil
}

func newCapturerWithBridge(bridge *rfb.Bridge, checkPerm func() bool) (*macCapturer, error) {
	c := &macCapturer{
		ready:             make(chan struct{}, 1),
		bridge:            bridge,
		checkPermissionFn: checkPerm,
	}
	if bridge == nil || !bridge.IsLocked() {
		if err := c.ensurePermission(); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (c *macCapturer) ensurePermission() error {
	c.mu.Lock()
	checked := c.permChecked
	c.mu.Unlock()
	if checked {
		return nil
	}
	var ok bool
	if c.checkPermissionFn != nil {
		ok = c.checkPermissionFn()
	} else {
		ok = cgPreflightScreenCaptureAccess() || cgRequestScreenCaptureAccess()
	}
	if !ok {
		return ErrPermission
	}
	c.mu.Lock()
	c.permChecked = true
	c.mu.Unlock()
	return nil
}

// SetAuthRequester forwards the session's credential requester to the lock
// bridge so locked-screen RFB authentication can prompt the connected client.
func (c *macCapturer) SetAuthRequester(fn server.AuthRequester) {
	if c.bridge != nil {
		c.bridge.SetAuthRequester(fn)
	}
}

func (c *macCapturer) pollInterval() time.Duration {
	if c.lockPoll > 0 {
		return c.lockPoll
	}
	return modePollInterval
}

// Still reports whether the screen still shows the last frame, which ends
// without another as the Mac locks: the locked screen's comes only once a
// client has signed in to Screen Sharing.
func (c *macCapturer) Still() bool {
	return c.bridge == nil || c.bridge.IsLocked() == c.showedLock.Load()
}

// Next returns the newest captured frame since the previous call, waiting
// until the display changes or ctx is done. It starts ScreenCaptureKit when
// unlocked, switches seamlessly to the loopback RFB bridge while locked, and
// stops both when ctx is done.
func (c *macCapturer) Next(ctx context.Context) (server.Frame, error) {
	for {
		if err := ctx.Err(); err != nil {
			c.stop()
			return nil, err
		}

		if c.bridge != nil && c.bridge.IsLocked() {
			c.stopSCStream()
			f, unlocked, err := c.nextLocked(ctx)
			if unlocked {
				continue
			}
			if err != nil {
				c.stop()
				return nil, err
			}
			c.showedLock.Store(true)
			return f, nil
		}

		if c.bridge != nil && c.bridge.Client() != nil {
			c.bridge.Deactivate()
		}

		if c.nativeNextFn != nil {
			if c.checkPermissionFn != nil {
				if err := c.ensurePermission(); err != nil {
					if c.bridge != nil && c.bridge.IsLocked() {
						continue
					}
					c.stop()
					return nil, err
				}
			}
			if c.nativeStartFn != nil {
				if err := c.nativeStartFn(ctx); err != nil {
					if c.bridge != nil && c.bridge.IsLocked() {
						continue
					}
					c.stop()
					return nil, err
				}
			}
			f, err := c.nativeNextFn(ctx)
			if err != nil {
				if c.bridge != nil && c.bridge.IsLocked() {
					c.stopSCStream()
					continue
				}
				c.stop()
				return nil, err
			}
			c.showedLock.Store(false)
			return f, nil
		}

		if err := c.ensureStarted(ctx); err != nil {
			if c.bridge != nil && c.bridge.IsLocked() {
				continue
			}
			return nil, err
		}

		f, locked, err := c.waitNativeFrame(ctx)
		if locked {
			c.stopSCStream()
			continue
		}
		if err != nil {
			c.stop()
			return nil, err
		}
		c.showedLock.Store(false)
		return f, nil
	}
}

func (c *macCapturer) waitNativeFrame(ctx context.Context) (f *Frame, locked bool, err error) {
	ticker := time.NewTicker(c.pollInterval())
	defer ticker.Stop()

	for {
		c.mu.Lock()
		f = c.latest
		c.latest = nil
		err = c.streamEr
		c.mu.Unlock()

		if f != nil {
			if time.Since(c.lastModeCheck) >= modePollInterval {
				c.maybeReconfigure(ctx)
			}
			return f, false, nil
		}
		if err != nil {
			if c.bridge != nil && c.bridge.IsLocked() {
				return nil, true, nil
			}
			return nil, false, err
		}

		select {
		case <-c.ready:
		case <-ticker.C:
			if c.bridge != nil && c.bridge.IsLocked() {
				return nil, true, nil
			}
			c.maybeReconfigure(ctx)
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
}

func (c *macCapturer) nextLocked(ctx context.Context) (f *Frame, unlocked bool, err error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if !c.bridge.IsLocked() {
			c.bridge.Deactivate()
			return nil, true, nil
		}

		cli, err := c.bridge.EnsureConnected(ctx)
		if err != nil {
			if errors.Is(err, rfb.ErrUnlocked) {
				c.bridge.Deactivate()
				return nil, true, nil
			}
			return nil, false, err
		}

		frameCtx, cancelFrame := context.WithCancel(ctx)
		unlockedCh := make(chan struct{})
		go func() {
			t := time.NewTicker(c.pollInterval())
			defer t.Stop()
			for {
				select {
				case <-frameCtx.Done():
					return
				case <-t.C:
					if !c.bridge.IsLocked() {
						close(unlockedCh)
						cancelFrame()
						return
					}
				}
			}
		}()

		rf, ferr := cli.NextFrame(frameCtx)
		cancelFrame()
		if ferr == nil && rf != nil {
			return NewFrame(codec.Frame{
				Format: codec.BGRA,
				Width:  rf.Width,
				Height: rf.Height,
				Data:   rf.Data,
				Stride: rf.Stride,
			}, rf.At, rf.Done), false, nil
		}

		select {
		case <-unlockedCh:
			c.bridge.Deactivate()
			return nil, true, nil
		default:
		}
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if !c.bridge.IsLocked() {
			c.bridge.Deactivate()
			return nil, true, nil
		}
		// RFB connection dropped while still locked; reconnect cleanly.
		c.bridge.DisconnectClient()
		t := time.NewTimer(c.pollInterval())
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return nil, false, ctx.Err()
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

	if err := c.ensurePermission(); err != nil {
		return err
	}

	_ = macos.WakeDisplay()

	var dispID uint32
	if c.patch != nil {
		dispID = c.patch.display
	} else {
		var ok bool
		if dispID, ok = display.DisplayID(c.display); !ok {
			return fmt.Errorf("capture: no display %s", c.display)
		}
	}
	leaveOutOthers(ctx)
	// What captures leave out must not change between the filter and the
	// stream that can update it.
	excluded.mu.RLock()
	defer excluded.mu.RUnlock()
	windows := excluded.all()
	content, _, err := shareable(ctx, windows)
	if err != nil {
		return err
	}
	defer objc.Send[struct{}](content, selRelease)
	scDisp, found := scDisplay(content, dispID)
	if scDisp == 0 {
		return errors.New("capture: ScreenCaptureKit found no displays")
	}
	if c.patch != nil && !found {
		return fmt.Errorf("capture: ScreenCaptureKit does not list display %d", dispID)
	}

	w, h := evenPixelSize(dispID)
	if c.patch != nil {
		w, h = c.patch.side, c.patch.side
	}
	if w <= 0 || h <= 0 {
		return errors.New("capture: the display has no active pixel mode")
	}

	filter := displayFilter(content, scDisp, windows)
	if filter == 0 {
		return errors.New("capture: failed to create SCContentFilter")
	}
	defer objc.Send[struct{}](filter, selRelease)

	cfg := makeStreamConfig(w, h)
	defer objc.Send[struct{}](cfg, selRelease)
	if c.patch != nil {
		objc.Send[struct{}](cfg, selSetSourceRect, c.patch.at)
		objc.Send[struct{}](cfg, selSetPixelFormat, pixFmtBGRA)
	}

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

	// The first picture may come before the start is reported, and none
	// follows it while the screen is still.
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

	if err := callWithErrorBlock(ctx, func(blk objc.Block) {
		objc.Send[struct{}](stream, selStartCapture, blk)
	}); err != nil {
		c.mu.Lock()
		if c.latest != nil {
			c.latest.Done()
			c.latest = nil
		}
		c.stream, c.delegate, c.queue, c.streamEr, c.running = 0, 0, 0, nil, false
		c.mu.Unlock()
		objc.Send[struct{}](stream, selRelease)
		dispatchRelease(queue)
		unregisterDelegate(del)
		objc.Send[struct{}](del, selRelease)
		return err
	}

	followOthers()
	return nil
}

func (c *macCapturer) stop() {
	c.stopSCStream()
	if c.bridge != nil {
		c.bridge.Deactivate()
	}
}

func (c *macCapturer) stopSCStream() {
	if c.nativeStopFn != nil {
		c.nativeStopFn()
	}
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
	if !c.running || c.stream == 0 || c.patch != nil {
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

// shareable returns what ScreenCaptureKit can capture now, which the caller
// releases, once that lists the windows, as one just shown may take a moment,
// and how many of them it still does not after a while.
func shareable(ctx context.Context, windows []uint32) (content objc.ID, missing int, err error) {
	deadline := time.Now().Add(shareableWait)
	for {
		content, err := shareableNow(ctx)
		if err != nil {
			return 0, 0, err
		}
		missing := len(windows) - len(scWindows(content, windows))
		if missing == 0 || time.Now().After(deadline) {
			return content, missing, nil
		}
		objc.Send[struct{}](content, selRelease)
		select {
		case <-time.After(shareableWait / 20):
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		}
	}
}

// shareableWait bounds how long shareable waits for windows.
const shareableWait = 2 * time.Second

func shareableNow(ctx context.Context) (objc.ID, error) {
	type result struct {
		content objc.ID
		err     error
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
		objc.Send[objc.ID](content, selRetain)
		ch <- result{content: content}
	})
	defer blk.Release()

	objc.Send[struct{}](objc.ID(objc.GetClass("SCShareableContent")), selGetShareableContent, false, true, blk)

	select {
	case r := <-ch:
		return r.content, r.err
	case <-ctx.Done():
		// Wait briefly so the block is not released while ScreenCaptureKit
		// is still invoking it.
		select {
		case r := <-ch:
			if r.content != 0 {
				objc.Send[struct{}](r.content, selRelease)
			}
		case <-time.After(2 * time.Second):
		}
		return 0, ctx.Err()
	}
}

// scDisplay returns content's display of ID target, or its first without it,
// and whether it found that one.
func scDisplay(content objc.ID, target uint32) (disp objc.ID, found bool) {
	displays := objc.Send[objc.ID](content, selDisplays)
	for i := range objc.Send[uint](displays, selCount) {
		d := objc.Send[objc.ID](displays, selObjectAtIndex, i)
		if objc.Send[uint32](d, selDisplayID) == target {
			return d, true
		}
		if i == 0 {
			disp = d
		}
	}
	return disp, false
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
