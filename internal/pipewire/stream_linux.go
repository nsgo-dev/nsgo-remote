//go:build linux && !android

package pipewire

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// libpipewire's functions the stream calls.
var (
	pwInit               func(argc, argv uintptr)
	pwMainLoopNew        func(props uintptr) uintptr
	pwMainLoopGetLoop    func(loop uintptr) uintptr
	pwMainLoopRun        func(loop uintptr) int32
	pwMainLoopQuit       func(loop uintptr) int32
	pwMainLoopDestroy    func(loop uintptr)
	pwContextNew         func(loop, props, size uintptr) uintptr
	pwContextConnectFD   func(ctx uintptr, fd int32, props, size uintptr) uintptr
	pwContextConnect     func(ctx uintptr, props, size uintptr) uintptr
	pwContextDestroy     func(ctx uintptr)
	pwCoreDisconnect     func(core uintptr) int32
	pwPropertiesNew      func(s string) uintptr
	pwStreamNew          func(core uintptr, name string, props uintptr) uintptr
	pwStreamAddListener  func(stream, hook, events, data uintptr)
	pwStreamConnect      func(stream uintptr, direction, target, flags uint32, params uintptr, n uint32) int32
	pwStreamUpdateParams func(stream, params uintptr, n uint32) int32
	pwStreamDequeue      func(stream uintptr) unsafe.Pointer
	pwStreamQueue        func(stream uintptr, buffer unsafe.Pointer) int32
	pwStreamDisconnect   func(stream uintptr) int32
	pwStreamDestroy      func(stream uintptr)

	loadOnce sync.Once
	loadErr  error

	// events is the pw_stream_events every stream listens with, telling
	// streams apart by the data its callbacks get.
	events []byte
)

const (
	directionInput   = 0
	flagAutoconnect  = 1 << 0
	flagMapBuffers   = 1 << 2
	stateError       = -1
	stateUnconnected = 0
	stateStreaming   = 3
	chunkCorrupted   = 1 << 0
	// anyNode is PW_ID_ANY, a target left to the session manager.
	anyNode = 0xffffffff
)

func load() error {
	loadOnce.Do(func() {
		lib, err := purego.Dlopen("libpipewire-0.3.so.0", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			loadErr = fmt.Errorf("pipewire: loading libpipewire: %w", err)
			return
		}
		for name, fn := range map[string]any{
			"pw_init": &pwInit, "pw_main_loop_new": &pwMainLoopNew, "pw_main_loop_get_loop": &pwMainLoopGetLoop,
			"pw_main_loop_run": &pwMainLoopRun, "pw_main_loop_quit": &pwMainLoopQuit,
			"pw_main_loop_destroy": &pwMainLoopDestroy, "pw_context_new": &pwContextNew,
			"pw_context_connect_fd": &pwContextConnectFD, "pw_context_connect": &pwContextConnect, "pw_context_destroy": &pwContextDestroy,
			"pw_core_disconnect": &pwCoreDisconnect, "pw_properties_new_string": &pwPropertiesNew,
			"pw_stream_new": &pwStreamNew, "pw_stream_add_listener": &pwStreamAddListener,
			"pw_stream_connect": &pwStreamConnect, "pw_stream_update_params": &pwStreamUpdateParams,
			"pw_stream_dequeue_buffer": &pwStreamDequeue, "pw_stream_queue_buffer": &pwStreamQueue,
			"pw_stream_disconnect": &pwStreamDisconnect, "pw_stream_destroy": &pwStreamDestroy,
		} {
			sym, err := purego.Dlsym(lib, name)
			if err != nil {
				loadErr = fmt.Errorf("pipewire: %w", err)
				return
			}
			purego.RegisterFunc(fn, sym)
		}
		pwInit(0, 0)
		// struct pw_stream_events, version 2: destroy, state_changed,
		// control_info, io_changed, param_changed, add_buffer,
		// remove_buffer, process, drained, command and trigger_done.
		if events, err = cmem(12 * 8); err != nil {
			loadErr = err
			return
		}
		table := unsafe.Slice((*uintptr)(unsafe.Pointer(&events[0])), 12)
		table[0] = 2
		table[2] = purego.NewCallback(onStateChanged)
		table[5] = purego.NewCallback(onParamChanged)
		table[8] = purego.NewCallback(onProcess)
	})
	return loadErr
}

// cmem returns zeroed memory outside Go's heap, for structures libpipewire
// keeps pointers to.
func cmem(n int) ([]byte, error) {
	return syscall.Mmap(-1, 0, (n+4095)/4096*4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
}

// Stream receives a PipeWire stream on a thread of its own: a video stream
// or, with audio set, the sound of the default output.
type Stream struct {
	h      Handler
	audio  *AudioHandler
	cursor bool
	handle uintptr

	loop, ctx, core, stream uintptr
	hook                    []byte

	format Format
	ended  bool
	// wasStreaming, lost, lostTimer, closing and gone are under streamsMu:
	// closing says Close was called, gone says the loop is destroyed, and
	// lostTimer ends the stream with lost unless its producer comes, or comes
	// back, before.
	wasStreaming  bool
	lost          error
	lostTimer     *time.Timer
	closing, gone bool
	done          chan struct{}
}

// Until a video stream's producer is taken for gone, a variable for tests.
// Only what PipeWire says of the stream counts, never how long a picture takes:
// a still screen's stream is streaming all the while.
var (
	// connectGrace is how long a new stream has to start streaming.
	connectGrace = 3 * time.Second
	// streamLostGrace is how long one that was streaming has to do so again
	// after its producer cleared the format or it failed. The portal says in
	// that time if the user ended the sharing, which is not to start again.
	streamLostGrace = 400 * time.Millisecond
)

var errNeverStarted = fmt.Errorf("%w before it sent anything", ErrStreamLost)

var (
	streamsMu sync.Mutex
	streams   = map[uintptr]*Stream{}
	nextID    uintptr
)

func lookup(data uintptr) *Stream {
	streamsMu.Lock()
	defer streamsMu.Unlock()
	return streams[data]
}

// Open connects to the PipeWire remote on fd, which it owns from then on,
// and receives node's video, with cursor metadata when cursor is set.
func Open(fd int, node uint32, cursor bool, h Handler) (*Stream, error) {
	if err := load(); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return start(&Stream{h: h, cursor: cursor, done: make(chan struct{})}, fd, node)
}

// OpenAudio connects to the session's PipeWire daemon and receives the
// sound the default output plays, from its monitor, in the format of
// AudioRate and AudioChannels.
func OpenAudio(h AudioHandler) (*Stream, error) {
	if err := load(); err != nil {
		return nil, err
	}
	return start(&Stream{h: Handler{End: h.End}, audio: &h, done: make(chan struct{})}, -1, 0)
}

func start(s *Stream, fd int, node uint32) (*Stream, error) {
	streamsMu.Lock()
	nextID++
	s.handle = nextID
	streams[s.handle] = s
	streamsMu.Unlock()
	started := make(chan error, 1)
	go s.run(fd, node, started)
	if err := <-started; err != nil {
		<-s.done
		return nil, err
	}
	return s, nil
}

// run sets the stream up and runs its loop on a thread of its own, where
// every callback comes.
func (s *Stream) run(fd int, node uint32, started chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(s.done)
	defer s.teardown()
	fail := func(err error) {
		started <- err
	}
	if s.loop = pwMainLoopNew(0); s.loop == 0 {
		syscall.Close(fd)
		fail(errors.New("pipewire: creating a main loop failed"))
		return
	}
	if s.ctx = pwContextNew(pwMainLoopGetLoop(s.loop), 0, 0); s.ctx == 0 {
		syscall.Close(fd)
		fail(errors.New("pipewire: creating a context failed"))
		return
	}
	props, format := "media.type=Video media.category=Capture media.role=Screen", enumFormat()
	if s.audio != nil {
		// The default output's monitor, in 10 ms cycles.
		props = "media.type=Audio media.category=Capture media.role=Music stream.capture.sink=true " +
			"node.name=nsgo-remote node.latency=480/48000"
		format = audioFormat()
		if s.core = pwContextConnect(s.ctx, 0, 0); s.core == 0 {
			fail(errors.New("pipewire: connecting to the session's PipeWire failed"))
			return
		}
	} else if s.core = pwContextConnectFD(s.ctx, int32(fd), 0, 0); s.core == 0 {
		fail(errors.New("pipewire: connecting to the portal's remote failed"))
		return
	}
	if s.stream = pwStreamNew(s.core, "nsgo-remote", pwPropertiesNew(props)); s.stream == 0 {
		fail(errors.New("pipewire: creating a stream failed"))
		return
	}
	var err error
	if s.hook, err = cmem(64); err != nil {
		fail(err)
		return
	}
	pwStreamAddListener(s.stream, uintptr(unsafe.Pointer(&s.hook[0])), uintptr(unsafe.Pointer(&events[0])), s.handle)
	params := []uintptr{uintptr(unsafe.Pointer(&format[0]))}
	if node == 0 {
		node = anyNode
	}
	res := pwStreamConnect(s.stream, directionInput, node, flagAutoconnect|flagMapBuffers, uintptr(unsafe.Pointer(&params[0])), 1)
	runtime.KeepAlive(format)
	runtime.KeepAlive(params)
	if res < 0 {
		fail(fmt.Errorf("pipewire: connecting the stream: %w", syscall.Errno(-res)))
		return
	}
	if s.audio == nil {
		s.awaitStream(connectGrace, errNeverStarted)
	}
	started <- nil
	pwMainLoopRun(s.loop)
}

func (s *Stream) teardown() {
	s.stopLostTimer()
	if s.stream != 0 {
		pwStreamDisconnect(s.stream)
		pwStreamDestroy(s.stream)
	}
	if s.core != 0 {
		pwCoreDisconnect(s.core)
	}
	if s.ctx != 0 {
		pwContextDestroy(s.ctx)
	}
	streamsMu.Lock()
	s.gone = true
	streamsMu.Unlock()
	if s.loop != 0 {
		pwMainLoopDestroy(s.loop)
	}
	if s.hook != nil {
		syscall.Munmap(s.hook)
	}
	streamsMu.Lock()
	delete(streams, s.handle)
	streamsMu.Unlock()
}

func (s *Stream) stopLostTimer() {
	streamsMu.Lock()
	if s.lostTimer != nil {
		s.lostTimer.Stop()
		s.lostTimer = nil
	}
	s.lost = nil
	streamsMu.Unlock()
}

// awaitStream ends the stream with err unless it streams within wait.
func (s *Stream) awaitStream(wait time.Duration, err error) {
	streamsMu.Lock()
	defer streamsMu.Unlock()
	if s.closing || s.ended || s.gone {
		return
	}
	s.lost = err
	if s.lostTimer != nil {
		s.lostTimer.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(wait, func() {
		streamsMu.Lock()
		if s.lostTimer != t {
			streamsMu.Unlock()
			return
		}
		lost := s.lost
		s.lostTimer = nil
		streamsMu.Unlock()
		s.end(lost)
	})
	s.lostTimer = t
}

// interrupted ends a video stream with err: one yet to start at once, and one
// that was streaming unless it does again.
func (s *Stream) interrupted(err error) {
	streamsMu.Lock()
	was := s.wasStreaming
	streamsMu.Unlock()
	if !was {
		s.end(err)
		return
	}
	s.awaitStream(streamLostGrace, err)
}

// Close stops the stream and waits until its thread is done.
func (s *Stream) Close() {
	streamsMu.Lock()
	s.closing = true
	if s.lostTimer != nil {
		s.lostTimer.Stop()
		s.lostTimer = nil
	}
	if !s.gone {
		pwMainLoopQuit(s.loop)
	}
	streamsMu.Unlock()
	<-s.done
}

// end reports the stream's end once, unless Close ended it, and stops its
// loop. Safe to call from either the stream's thread or the lost-stream timer.
func (s *Stream) end(err error) {
	streamsMu.Lock()
	if s.ended {
		streamsMu.Unlock()
		return
	}
	s.ended = true
	closing := s.closing
	gone := s.gone
	if s.lostTimer != nil {
		s.lostTimer.Stop()
		s.lostTimer = nil
	}
	if !gone {
		pwMainLoopQuit(s.loop)
	}
	streamsMu.Unlock()
	if !closing && s.h.End != nil {
		s.h.End(err)
	}
}

func onStateChanged(data, old, state uintptr, msg *byte) {
	s := lookup(data)
	if s == nil {
		return
	}
	switch int32(uint32(state)) {
	case stateStreaming:
		streamsMu.Lock()
		s.wasStreaming = true
		streamsMu.Unlock()
		s.stopLostTimer()
	case stateError:
		text := "unknown error"
		if msg != nil {
			text = goString(msg)
		}
		if s.audio != nil {
			s.end(fmt.Errorf("pipewire: the stream failed: %s", text))
			return
		}
		// The reason comes as a text alone. The usual one is that the producer
		// went before the stream reached it, as a monitor's does when its mode
		// changes: a new stream finds the next producer, or fails as this one.
		s.interrupted(fmt.Errorf("%w: %s", ErrStreamLost, text))
	case stateUnconnected:
		if int32(uint32(old)) != stateUnconnected {
			s.end(errors.New("pipewire: the stream disconnected"))
		}
	}
}

func onParamChanged(data, id uintptr, param *uint32) {
	s := lookup(data)
	// An audio stream takes the one format it offers, in the buffers
	// PipeWire chooses.
	if s == nil || s.audio != nil || uint32(id) != paramFormat {
		return
	}
	if param == nil {
		if s.format != (Format{}) {
			s.awaitStream(streamLostGrace, ErrStreamLost)
		}
		return
	}
	streamsMu.Lock()
	was := s.wasStreaming
	streamsMu.Unlock()
	if was {
		s.stopLostTimer()
	} else {
		s.awaitStream(connectGrace, errNeverStarted)
	}
	f, err := parseFormat(unsafe.Slice((*byte)(unsafe.Pointer(param)), 8+int(*param)))
	if err != nil {
		s.end(err)
		return
	}
	s.format = f
	list := bufferParams(s.cursor)
	ptrs := make([]uintptr, len(list))
	for i, p := range list {
		ptrs[i] = uintptr(unsafe.Pointer(&p[0]))
	}
	pwStreamUpdateParams(s.stream, uintptr(unsafe.Pointer(&ptrs[0])), uint32(len(ptrs)))
	runtime.KeepAlive(list)
	runtime.KeepAlive(ptrs)
}

// spa_buffer, spa_meta, spa_data and spa_chunk, as laid out on 64-bit
// systems.
type (
	spaBuffer struct {
		nMetas, nDatas uint32
		metas          *spaMeta
		datas          *spaData
	}
	spaMeta struct {
		typ, size uint32
		data      *byte
	}
	spaData struct {
		typ, flags         uint32
		fd                 int64
		mapOffset, maxSize uint32
		data               *byte
		chunk              *spaChunk
	}
	spaChunk struct {
		offset, size  uint32
		stride, flags int32
	}
)

// onProcess takes every buffer waiting, passes each one's cursor and the
// newest picture on, and gives them back.
func onProcess(data uintptr) {
	s := lookup(data)
	if s == nil {
		return
	}
	if s.audio != nil {
		s.processAudio()
		return
	}
	var bufs []unsafe.Pointer
	for {
		b := pwStreamDequeue(s.stream)
		if b == nil {
			break
		}
		bufs = append(bufs, b)
	}
	var picture *spaData
	for _, b := range bufs {
		sb := *(**spaBuffer)(unsafe.Pointer(b))
		if sb == nil {
			continue
		}
		if s.h.Cursor != nil {
			for _, m := range unsafe.Slice(sb.metas, sb.nMetas) {
				if m.typ == metaCursor && m.data != nil {
					if c, ok := parseCursor(unsafe.Slice(m.data, m.size)); ok {
						s.h.Cursor(c)
					}
				}
			}
		}
		if sb.nDatas == 0 {
			continue
		}
		d := sb.datas
		if d.data == nil || d.chunk == nil {
			continue
		}
		c := d.chunk
		// A chunk without data is an update of the cursor alone.
		if c.size > 0 && c.flags&chunkCorrupted == 0 {
			picture = d
		}
	}
	if picture != nil && s.h.Frame != nil && s.format.Width > 0 {
		c := picture.chunk
		stride := int(c.stride)
		if stride < s.format.Width*4 {
			stride = s.format.Width * 4
		}
		need := (s.format.Height-1)*stride + s.format.Width*4
		off := int(c.offset)
		if off+need <= int(picture.maxSize) {
			s.h.Frame(s.format, unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(picture.data), off)), need), stride)
		}
	}
	for _, b := range bufs {
		pwStreamQueue(s.stream, b)
	}
}

// processAudio passes every buffer waiting on, in order, and gives them
// back.
func (s *Stream) processAudio() {
	for {
		b := pwStreamDequeue(s.stream)
		if b == nil {
			return
		}
		if sb := *(**spaBuffer)(unsafe.Pointer(b)); sb != nil && sb.nDatas > 0 {
			d := sb.datas
			if c := d.chunk; d.data != nil && c != nil && c.size > 0 && c.flags&chunkCorrupted == 0 &&
				uint64(c.offset)+uint64(c.size) <= uint64(d.maxSize) && s.audio.Samples != nil {
				n := int(c.size) / 4 / AudioChannels * AudioChannels
				s.audio.Samples(unsafe.Slice((*float32)(unsafe.Add(unsafe.Pointer(d.data), c.offset)), n))
			}
		}
		pwStreamQueue(s.stream, b)
	}
}

func goString(p *byte) string {
	var n int
	for *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(p, n))
}
