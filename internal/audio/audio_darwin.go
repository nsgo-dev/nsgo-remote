//go:build darwin && !ios

package audio

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/nsgo-dev/nsgo-remote/internal/macos"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// ScreenCaptureKit's and CoreAudio's constants the capture uses.
const (
	outputScreen = 0 // SCStreamOutputTypeScreen
	outputAudio  = 1 // SCStreamOutputTypeAudio

	formatLinearPCM     = 0x6c70636d // kAudioFormatLinearPCM, 'lpcm'
	formatFlagFloat     = 1 << 0     // kAudioFormatFlagIsFloat
	formatFlagNonInterl = 1 << 5     // kAudioFormatFlagIsNonInterleaved

	// maxBuffers bounds the planes of one sample buffer the capture reads.
	maxBuffers = 8
)

// streamDescription is CoreAudio's AudioStreamBasicDescription.
type streamDescription struct {
	sampleRate       float64
	formatID         uint32
	formatFlags      uint32
	bytesPerPacket   uint32
	framesPerPacket  uint32
	bytesPerFrame    uint32
	channelsPerFrame uint32
	bitsPerChannel   uint32
	reserved         uint32
}

// bufferList is CoreAudio's AudioBufferList with room for maxBuffers.
type bufferList struct {
	count   uint32
	_       uint32
	buffers [maxBuffers]struct {
		channels, size uint32
		data           unsafe.Pointer
	}
}

// cmTime is CoreMedia's CMTime.
type cmTime struct {
	value     int64
	timescale int32
	flags     uint32
	epoch     int64
}

var (
	loadOnce sync.Once
	loadErr  error

	cmSampleBufferGetNumSamples        func(sbuf uintptr) int
	cmSampleBufferGetFormatDescription func(sbuf uintptr) uintptr
	cmAudioFormatDescriptionGetASBD    func(desc uintptr) *streamDescription
	cmSampleBufferGetAudioBufferList   func(sbuf uintptr, sizeNeeded *uintptr, list *bufferList, size uintptr, structAlloc, blockAlloc uintptr, flags uint32, block *uintptr) int32
	cgPreflightScreenCaptureAccess     func() bool
	dispatchQueueCreate                func(label *byte, attr uintptr) uintptr
	dispatchRelease                    func(obj uintptr)

	outputClass objc.Class
	sel         struct {
		alloc, init, release, retain, count, objectAtIndex, array, displays      objc.SEL
		respondsTo, shareable, initWithDisplay, setWidth, setHeight              objc.SEL
		setMinInterval, setQueueDepth, setCapturesAudio, setSampleRate           objc.SEL
		setChannelCount, setExcludesCurrentProcessAudio, initWithFilter          objc.SEL
		addOutput, start, stop, code, localizedDescription, utf8, setShowsCursor objc.SEL
	}

	capturesMu sync.RWMutex
	captures   = map[objc.ID]*capture{}
)

func load() error {
	loadOnce.Do(func() {
		if loadErr = macos.Load(); loadErr != nil {
			return
		}
		if loadErr = macos.Bind(macos.CoreGraphics, map[string]any{
			"CGPreflightScreenCaptureAccess": &cgPreflightScreenCaptureAccess,
		}, nil); loadErr != nil {
			return
		}
		for _, name := range []string{"Foundation", "CoreAudio"} {
			if _, err := macos.Open(name); err != nil {
				loadErr = err
				return
			}
		}
		cm, err := macos.Open("CoreMedia")
		if err != nil {
			loadErr = err
			return
		}
		if loadErr = macos.Bind(cm, map[string]any{
			"CMSampleBufferGetNumSamples":                             &cmSampleBufferGetNumSamples,
			"CMSampleBufferGetFormatDescription":                      &cmSampleBufferGetFormatDescription,
			"CMAudioFormatDescriptionGetStreamBasicDescription":       &cmAudioFormatDescriptionGetASBD,
			"CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer": &cmSampleBufferGetAudioBufferList,
		}, nil); loadErr != nil {
			return
		}
		if _, err := macos.Open("ScreenCaptureKit"); err != nil {
			loadErr = err
			return
		}
		libSys, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			loadErr = fmt.Errorf("audio: opening libSystem: %w", err)
			return
		}
		if loadErr = macos.Bind(libSys, map[string]any{
			"dispatch_queue_create": &dispatchQueueCreate,
			"dispatch_release":      &dispatchRelease,
		}, nil); loadErr != nil {
			return
		}
		for p, name := range map[*objc.SEL]string{
			&sel.alloc: "alloc", &sel.init: "init", &sel.release: "release", &sel.retain: "retain",
			&sel.count: "count", &sel.objectAtIndex: "objectAtIndex:", &sel.array: "array",
			&sel.displays: "displays", &sel.respondsTo: "respondsToSelector:",
			&sel.shareable:       "getShareableContentExcludingDesktopWindows:onScreenWindowsOnly:completionHandler:",
			&sel.initWithDisplay: "initWithDisplay:excludingWindows:",
			&sel.setWidth:        "setWidth:", &sel.setHeight: "setHeight:",
			&sel.setMinInterval: "setMinimumFrameInterval:", &sel.setQueueDepth: "setQueueDepth:",
			&sel.setCapturesAudio: "setCapturesAudio:", &sel.setSampleRate: "setSampleRate:",
			&sel.setChannelCount:                "setChannelCount:",
			&sel.setExcludesCurrentProcessAudio: "setExcludesCurrentProcessAudio:",
			&sel.setShowsCursor:                 "setShowsCursor:",
			&sel.initWithFilter:                 "initWithFilter:configuration:delegate:",
			&sel.addOutput:                      "addStreamOutput:type:sampleHandlerQueue:error:",
			&sel.start:                          "startCaptureWithCompletionHandler:",
			&sel.stop:                           "stopCaptureWithCompletionHandler:",
			&sel.code:                           "code", &sel.localizedDescription: "localizedDescription",
			&sel.utf8: "UTF8String",
		} {
			*p = objc.RegisterName(name)
		}
		var protos []*objc.Protocol
		for _, name := range []string{"SCStreamOutput", "SCStreamDelegate"} {
			if p := objc.GetProtocol(name); p != nil {
				protos = append(protos, p)
			}
		}
		cls, err := objc.RegisterClass("NSGoRemoteAudioOutput", objc.GetClass("NSObject"), protos, nil, []objc.MethodDef{
			{Cmd: objc.RegisterName("stream:didOutputSampleBuffer:ofType:"), Fn: onSample},
			{Cmd: objc.RegisterName("stream:didStopWithError:"), Fn: onStopped},
		})
		if err != nil {
			loadErr = fmt.Errorf("audio: registering ScreenCaptureKit's output: %w", err)
			return
		}
		outputClass = cls
	})
	return loadErr
}

// source captures the system's sound through ScreenCaptureKit.
type source struct{}

// New returns the macOS sound capture, which needs the Screen Recording
// permission that capturing the display asks for.
func New() (server.AudioSource, error) {
	if err := load(); err != nil {
		return nil, err
	}
	return source{}, nil
}

// capture is one ScreenCaptureKit stream of the system's sound, every app's
// but this one's, so a client in this process never hears itself.
type capture struct {
	*queue
	stream, output objc.ID
	dispatch       uintptr
	conv           converter
	stopOnce       sync.Once
}

// Open implements server.AudioSource.
func (source) Open() (server.AudioCapture, error) {
	if !cgPreflightScreenCaptureAccess() {
		return nil, errors.New("audio: macOS blocks capturing the sound until Screen & System Audio Recording is allowed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	disp, err := firstDisplay(ctx)
	if err != nil {
		return nil, err
	}
	defer objc.Send[struct{}](disp, sel.release)
	filter := objc.Send[objc.ID](objc.ID(objc.GetClass("SCContentFilter")), sel.alloc)
	filter = objc.Send[objc.ID](filter, sel.initWithDisplay, disp, objc.Send[objc.ID](objc.ID(objc.GetClass("NSArray")), sel.array))
	if filter == 0 {
		return nil, errors.New("audio: creating SCContentFilter failed")
	}
	defer objc.Send[struct{}](filter, sel.release)
	cfg := objc.Send[objc.ID](objc.ID(objc.GetClass("SCStreamConfiguration")), sel.alloc)
	cfg = objc.Send[objc.ID](cfg, sel.init)
	defer objc.Send[struct{}](cfg, sel.release)
	if !objc.Send[bool](cfg, sel.respondsTo, sel.setCapturesAudio) {
		return nil, errors.New("audio: ScreenCaptureKit captures sound from macOS 13")
	}
	// The stream needs a picture; the smallest at one a second costs
	// nothing.
	objc.Send[struct{}](cfg, sel.setWidth, uint(2))
	objc.Send[struct{}](cfg, sel.setHeight, uint(2))
	objc.Send[struct{}](cfg, sel.setShowsCursor, false)
	objc.Send[struct{}](cfg, sel.setQueueDepth, int(3))
	objc.Send[struct{}](cfg, sel.setMinInterval, cmTime{value: 1, timescale: 1, flags: 1})
	objc.Send[struct{}](cfg, sel.setCapturesAudio, true)
	objc.Send[struct{}](cfg, sel.setSampleRate, int(server.AudioSampleRate))
	objc.Send[struct{}](cfg, sel.setChannelCount, int(server.AudioChannels))
	objc.Send[struct{}](cfg, sel.setExcludesCurrentProcessAudio, true)

	c := &capture{queue: newQueue()}
	c.output = objc.Send[objc.ID](objc.Send[objc.ID](objc.ID(outputClass), sel.alloc), sel.init)
	capturesMu.Lock()
	captures[c.output] = c
	capturesMu.Unlock()
	c.stream = objc.Send[objc.ID](objc.Send[objc.ID](objc.ID(objc.GetClass("SCStream")), sel.alloc), sel.initWithFilter, filter, cfg, c.output)
	if c.stream == 0 {
		c.release()
		return nil, errors.New("audio: creating SCStream failed")
	}
	label := []byte("dev.nsgo.remote.audio\x00")
	c.dispatch = dispatchQueueCreate(&label[0], 0)
	for _, kind := range []int{outputAudio, outputScreen} {
		var nsErr objc.ID
		if !objc.Send[bool](c.stream, sel.addOutput, c.output, kind, c.dispatch, &nsErr) {
			c.release()
			return nil, nsError(nsErr, "addStreamOutput")
		}
	}
	if err := withErrorBlock(ctx, func(b objc.Block) { objc.Send[struct{}](c.stream, sel.start, b) }); err != nil {
		c.release()
		return nil, err
	}
	return c, nil
}

// Close implements server.AudioCapture.
func (c *capture) Close() error {
	c.stopOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		withErrorBlock(ctx, func(b objc.Block) { objc.Send[struct{}](c.stream, sel.stop, b) })
		c.release()
		c.fail(errors.New("audio: the capture closed"))
	})
	return nil
}

func (c *capture) release() {
	capturesMu.Lock()
	delete(captures, c.output)
	capturesMu.Unlock()
	if c.stream != 0 {
		objc.Send[struct{}](c.stream, sel.release)
		c.stream = 0
	}
	if c.output != 0 {
		objc.Send[struct{}](c.output, sel.release)
		c.output = 0
	}
	if c.dispatch != 0 {
		dispatchRelease(c.dispatch)
		c.dispatch = 0
	}
}

// onSample takes a buffer of sound, on the capture's dispatch queue.
func onSample(self objc.ID, _ objc.SEL, _ objc.ID, sbuf uintptr, kind int) {
	if kind != outputAudio || sbuf == 0 {
		return
	}
	now := time.Now()
	capturesMu.RLock()
	c := captures[self]
	capturesMu.RUnlock()
	if c == nil {
		return
	}
	n := cmSampleBufferGetNumSamples(sbuf)
	desc := cmSampleBufferGetFormatDescription(sbuf)
	if n <= 0 || desc == 0 {
		return
	}
	asbd := cmAudioFormatDescriptionGetASBD(desc)
	if asbd == nil || asbd.formatID != formatLinearPCM || asbd.formatFlags&formatFlagFloat == 0 || asbd.bitsPerChannel != 32 || asbd.channelsPerFrame == 0 {
		return
	}
	// CoreMedia takes the list's size only as exactly what it needs.
	var list bufferList
	var block, need uintptr
	if cmSampleBufferGetAudioBufferList(sbuf, &need, nil, 0, 0, 0, 0, nil) != 0 || need > unsafe.Sizeof(list) {
		return
	}
	if cmSampleBufferGetAudioBufferList(sbuf, nil, &list, need, 0, 0, 0, &block) != 0 {
		return
	}
	defer macos.CFRelease(block)
	channels := int(asbd.channelsPerFrame)
	var planesBuf [maxBuffers][]float32
	planes := planesBuf[:min(int(list.count), maxBuffers)]
	for i := range planes {
		b := list.buffers[i]
		if b.data == nil {
			return
		}
		planes[i] = unsafe.Slice((*float32)(b.data), b.size/4)
	}
	c.conv.channels, c.conv.rate, c.conv.format = channels, int(asbd.sampleRate), sampleFloat32
	var pcm []float32
	if asbd.formatFlags&formatFlagNonInterl != 0 {
		if len(planes) < channels {
			return
		}
		for _, p := range planes[:channels] {
			if len(p) < n {
				return
			}
		}
		pcm = c.conv.convertPlanarFloat32(make([]float32, 0, n*server.AudioChannels), planes[:channels], n)
	} else {
		if len(planes) == 0 || len(planes[0]) < n*channels {
			return
		}
		pcm = c.conv.convertInterleaved(make([]float32, 0, n*server.AudioChannels), unsafe.Pointer(&planes[0][0]), n)
	}
	// The buffer's last frame was captured about now.
	c.put(pcm, now.Add(-framesDuration(n, c.conv.rate)))
}

// onStopped ends the capture ScreenCaptureKit stopped, as it does when the
// permission is taken back.
func onStopped(self objc.ID, _ objc.SEL, _ objc.ID, errObj objc.ID) {
	capturesMu.RLock()
	c := captures[self]
	capturesMu.RUnlock()
	if c != nil {
		c.fail(nsError(errObj, "the stream stopped"))
	}
}

// firstDisplay returns, retained, a display ScreenCaptureKit captures, as a
// stream of sound needs one.
func firstDisplay(ctx context.Context) (objc.ID, error) {
	type result struct {
		disp objc.ID
		err  error
	}
	ch := make(chan result, 1)
	blk := objc.NewBlock(func(_ objc.Block, content, errObj objc.ID) {
		if errObj != 0 || content == 0 {
			ch <- result{err: nsError(errObj, "SCShareableContent")}
			return
		}
		displays := objc.Send[objc.ID](content, sel.displays)
		if objc.Send[uint](displays, sel.count) == 0 {
			ch <- result{err: errors.New("audio: ScreenCaptureKit found no displays")}
			return
		}
		d := objc.Send[objc.ID](displays, sel.objectAtIndex, uint(0))
		objc.Send[objc.ID](d, sel.retain)
		ch <- result{disp: d}
	})
	defer blk.Release()
	objc.Send[struct{}](objc.ID(objc.GetClass("SCShareableContent")), sel.shareable, false, true, blk)
	select {
	case r := <-ch:
		return r.disp, r.err
	case <-ctx.Done():
		// The block may still run; let it finish before it is released.
		select {
		case r := <-ch:
			if r.disp != 0 {
				objc.Send[struct{}](r.disp, sel.release)
			}
		case <-time.After(2 * time.Second):
		}
		return 0, ctx.Err()
	}
}

// withErrorBlock calls invoke with a completion block taking an NSError and
// waits for it.
func withErrorBlock(ctx context.Context, invoke func(objc.Block)) error {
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
		return fmt.Errorf("audio: %s failed", op)
	}
	code := objc.Send[int](errObj, sel.code)
	if desc := objc.Send[objc.ID](errObj, sel.localizedDescription); desc != 0 {
		if s := objc.Send[*byte](desc, sel.utf8); s != nil {
			return fmt.Errorf("audio: %s: %s (code %d)", op, cString(s), code)
		}
	}
	return fmt.Errorf("audio: %s failed (code %d)", op, code)
}

func cString(p *byte) string {
	var n int
	for *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(p, n))
}
