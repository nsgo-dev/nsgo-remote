package audio

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-remote/server"
)

var (
	ole32                     = syscall.NewLazyDLL("ole32.dll")
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	coInitializeEx            = ole32.NewProc("CoInitializeEx")
	coUninitialize            = ole32.NewProc("CoUninitialize")
	coCreateInstance          = ole32.NewProc("CoCreateInstance")
	coTaskMemFree             = ole32.NewProc("CoTaskMemFree")
	queryPerformanceCounter   = kernel32.NewProc("QueryPerformanceCounter")
	queryPerformanceFrequency = kernel32.NewProc("QueryPerformanceFrequency")
)

type guid struct {
	d1     uint32
	d2, d3 uint16
	d4     [8]byte
}

var (
	clsidDeviceEnumerator = guid{0xbcde0395, 0xe52f, 0x467c, [8]byte{0x8e, 0x3d, 0xc4, 0x57, 0x92, 0x91, 0x69, 0x2e}}
	iidDeviceEnumerator   = guid{0xa95664d2, 0x9614, 0x4f35, [8]byte{0xa7, 0x46, 0xde, 0x8d, 0xb6, 0x36, 0x17, 0xe6}}
	iidAudioClient        = guid{0x1cb9ad4c, 0xdbfa, 0x4c32, [8]byte{0xb1, 0x78, 0xc2, 0xf5, 0x68, 0xa7, 0x03, 0xb2}}
	iidAudioCaptureClient = guid{0xc8adbd64, 0xe71e, 0x48a0, [8]byte{0xa4, 0xde, 0x18, 0x5c, 0x39, 0x5c, 0xd3, 0x17}}
	subtypeFloat          = guid{0x00000003, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	subtypePCM            = guid{0x00000001, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
)

// The Core Audio constants and virtual table indexes the capture uses, from
// mmdeviceapi.h and audioclient.h.
const (
	coinitMultithreaded = 0
	clsctxAll           = 0x17
	eRender             = 0
	eConsole            = 0

	streamLoopback    = 0x00020000 // AUDCLNT_STREAMFLAGS_LOOPBACK
	streamAutoConvert = 0x80000000 // AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM
	streamSRCQuality  = 0x08000000 // AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY
	bufferSilent      = 0x2        // AUDCLNT_BUFFERFLAGS_SILENT

	formatPCM        = 1
	formatFloat      = 3
	formatExtensible = 0xfffe

	enumGetDefaultEndpoint = 4
	deviceActivate         = 3
	clientInitialize       = 3
	clientGetMixFormat     = 8
	clientStart            = 10
	clientStop             = 11
	clientGetService       = 14
	captureGetBuffer       = 3
	captureReleaseBuffer   = 4
	captureNextPacketSize  = 5

	// bufferDuration is the loopback's buffer in 100 ns units, room for
	// the polls between.
	bufferDuration = 200 * 10_000
	// pollInterval is how often the capture takes what the system played.
	pollInterval = 5 * time.Millisecond
)

// com is a COM interface pointer: its first word is the virtual table.
type com struct{ vtbl *[32]uintptr }

//go:uintptrescapes
func (o *com) call(i int, args ...uintptr) hresult {
	r, _, _ := syscall.SyscallN(o.vtbl[i], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return hresult(r)
}

func (o *com) release() {
	if o != nil {
		o.call(2)
	}
}

type hresult int32

// errNotFound is E_NOTFOUND, the default output's error on a machine
// without one.
const errNotFound hresult = -0x7FF8FB70 // 0x80070490

func (hr hresult) failed() bool  { return hr < 0 }
func (hr hresult) Error() string { return fmt.Sprintf("audio: HRESULT 0x%08X", uint32(hr)) }

// waveFormat is WAVEFORMATEXTENSIBLE, whose first 18 bytes are
// WAVEFORMATEX.
type waveFormat struct {
	tag, channels    uint16
	rate, byteRate   uint32
	blockAlign, bits uint16
	extra            uint16
	validBits        uint16
	channelMask      uint32
	subFormat        guid
}

// source captures the default output through WASAPI loopback.
type source struct{}

// New returns the Windows sound capture.
func New() (server.AudioSource, error) {
	if err := ole32.Load(); err != nil {
		return nil, err
	}
	return source{}, nil
}

// capture runs one loopback capture on a thread of its own, where COM keeps
// its objects.
type capture struct {
	*queue
	stop chan struct{}
	done chan struct{}
}

// Open implements server.AudioSource.
func (source) Open() (server.AudioCapture, error) {
	c := &capture{queue: newQueue(), stop: make(chan struct{}), done: make(chan struct{})}
	started := make(chan error, 1)
	go c.run(started)
	if err := <-started; err != nil {
		<-c.done
		return nil, err
	}
	return c, nil
}

// Close implements server.AudioCapture.
func (c *capture) Close() error {
	select {
	case <-c.stop:
	default:
		close(c.stop)
	}
	<-c.done
	c.fail(errors.New("audio: the capture closed"))
	return nil
}

func (c *capture) run(started chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(c.done)
	if hr := hresult(callProc(coInitializeEx, 0, coinitMultithreaded)); hr.failed() {
		started <- hr
		return
	}
	defer coUninitialize.Call()
	client, capt, conv, err := openLoopback()
	if err != nil {
		started <- err
		return
	}
	defer client.release()
	defer capt.release()
	if hr := client.call(clientStart); hr.failed() {
		started <- fmt.Errorf("audio: starting the loopback: %w", hr)
		return
	}
	defer client.call(clientStop)
	started <- nil
	freq := qpcFrequency()
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-t.C:
		}
		if err := c.drain(capt, conv, freq); err != nil {
			// A device gone or changed ends the capture; the session
			// opens the new default.
			c.fail(err)
			return
		}
	}
}

// drain takes every packet the loopback holds.
func (c *capture) drain(capt *com, conv *converter, freq int64) error {
	for {
		var next uint32
		if hr := capt.call(captureNextPacketSize, uintptr(unsafe.Pointer(&next))); hr.failed() {
			return hr
		}
		if next == 0 {
			return nil
		}
		var data unsafe.Pointer
		var frames, flags uint32
		var qpc uint64
		if hr := capt.call(captureGetBuffer, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&frames)),
			uintptr(unsafe.Pointer(&flags)), 0, uintptr(unsafe.Pointer(&qpc))); hr.failed() {
			return hr
		}
		n := int(frames)
		var at time.Time
		if now := qpcNow(freq); qpc != 0 && now >= qpc {
			// The position is when the packet's first frame was captured,
			// in 100 ns units of the performance counter.
			at = time.Now().Add(-time.Duration(now-qpc) * 100)
		} else {
			at = time.Now().Add(-framesDuration(n, conv.rate))
		}
		var pcm []float32
		if flags&bufferSilent != 0 || data == nil {
			pcm = conv.convert(make([]float32, 0, n*server.AudioChannels), n, func(int, int) float32 { return 0 })
		} else {
			dst := make([]float32, 0, n*server.AudioChannels)
			total := n * conv.channels
			switch conv.format {
			case sampleInt16:
				pcm = conv.convertInterleavedInt16(dst, unsafe.Slice((*int16)(data), total), n)
			case sampleInt32:
				pcm = conv.convertInterleavedInt32(dst, unsafe.Slice((*int32)(data), total), n)
			default:
				pcm = conv.convertInterleavedFloat32(dst, unsafe.Slice((*float32)(data), total), n)
			}
		}
		capt.call(captureReleaseBuffer, uintptr(frames))
		c.put(pcm, at)
	}
}

// openLoopback opens the default output's loopback: in the sound's format
// where the system converts to it, else in its mix format, which the
// returned converter turns into it.
func openLoopback() (client, capt *com, conv *converter, err error) {
	var enum *com
	if hr := hresult(callProc(coCreateInstance, uintptr(unsafe.Pointer(&clsidDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)))); hr.failed() {
		return nil, nil, nil, fmt.Errorf("audio: creating the device enumerator: %w", hr)
	}
	defer enum.release()
	var dev *com
	if hr := enum.call(enumGetDefaultEndpoint, eRender, eConsole, uintptr(unsafe.Pointer(&dev))); hr.failed() {
		return nil, nil, nil, fmt.Errorf("audio: no default output: %w", hr)
	}
	defer dev.release()
	activate := func() (*com, error) {
		var c *com
		if hr := dev.call(deviceActivate, uintptr(unsafe.Pointer(&iidAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&c))); hr.failed() {
			return nil, fmt.Errorf("audio: activating the output's client: %w", hr)
		}
		return c, nil
	}
	if client, err = activate(); err != nil {
		return nil, nil, nil, err
	}
	want := waveFormat{
		tag: formatExtensible, channels: server.AudioChannels, rate: server.AudioSampleRate,
		byteRate: server.AudioSampleRate * server.AudioChannels * 4, blockAlign: server.AudioChannels * 4, bits: 32,
		extra: 22, validBits: 32, channelMask: 0x3, subFormat: subtypeFloat,
	}
	hr := client.call(clientInitialize, 0, streamLoopback|streamAutoConvert|streamSRCQuality, bufferDuration, 0, uintptr(unsafe.Pointer(&want)), 0)
	if !hr.failed() {
		conv = &converter{channels: server.AudioChannels, rate: server.AudioSampleRate, format: sampleFloat32}
	} else {
		// A system that will not convert gives its mix format.
		client.release()
		if client, err = activate(); err != nil {
			return nil, nil, nil, err
		}
		var mix *waveFormat
		if hr := client.call(clientGetMixFormat, uintptr(unsafe.Pointer(&mix))); hr.failed() {
			client.release()
			return nil, nil, nil, fmt.Errorf("audio: reading the mix format: %w", hr)
		}
		defer callProc(coTaskMemFree, uintptr(unsafe.Pointer(mix)))
		if conv, err = mixConverter(mix); err != nil {
			client.release()
			return nil, nil, nil, err
		}
		if hr := client.call(clientInitialize, 0, streamLoopback, bufferDuration, 0, uintptr(unsafe.Pointer(mix)), 0); hr.failed() {
			client.release()
			return nil, nil, nil, fmt.Errorf("audio: starting the loopback: %w", hr)
		}
	}
	if hr := client.call(clientGetService, uintptr(unsafe.Pointer(&iidAudioCaptureClient)), uintptr(unsafe.Pointer(&capt))); hr.failed() {
		client.release()
		return nil, nil, nil, fmt.Errorf("audio: the loopback's capture client: %w", hr)
	}
	return client, capt, conv, nil
}

// mixConverter returns the converter of a mix format of 32-bit floats or
// 16- or 32-bit integers.
func mixConverter(f *waveFormat) (*converter, error) {
	tag := f.tag
	if tag == formatExtensible && f.extra >= 22 {
		switch f.subFormat {
		case subtypeFloat:
			tag = formatFloat
		case subtypePCM:
			tag = formatPCM
		}
	}
	conv := &converter{channels: int(f.channels), rate: int(f.rate)}
	switch {
	case tag == formatFloat && f.bits == 32:
		conv.format = sampleFloat32
	case tag == formatPCM && f.bits == 16:
		conv.format = sampleInt16
	case tag == formatPCM && f.bits == 32:
		conv.format = sampleInt32
	default:
		return nil, fmt.Errorf("audio: a mix format of tag %#x and %d bits", f.tag, f.bits)
	}
	if conv.channels < 1 || conv.rate <= 0 || int(f.blockAlign) != conv.channels*int(f.bits)/8 {
		return nil, fmt.Errorf("audio: a mix format of %d channels at %d Hz", conv.channels, conv.rate)
	}
	return conv, nil
}

func callProc(p *syscall.LazyProc, args ...uintptr) uintptr {
	r, _, _ := p.Call(args...)
	return r
}

func qpcFrequency() int64 {
	var f int64
	queryPerformanceFrequency.Call(uintptr(unsafe.Pointer(&f)))
	return f
}

// qpcNow is the performance counter now in 100 ns units.
func qpcNow(freq int64) uint64 {
	var c int64
	queryPerformanceCounter.Call(uintptr(unsafe.Pointer(&c)))
	if freq <= 0 {
		return 0
	}
	return uint64(c/freq*10_000_000 + c%freq*10_000_000/freq)
}
