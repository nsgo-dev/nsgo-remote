//go:build linux && !android

package capture

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/wayland"
)

// compositor is a fake compositor on the other end of a socket pair,
// offering wl_shm, one output and the capture protocols. The test answers
// each capture it receives.
type compositor struct {
	t        *testing.T
	c        *net.UnixConn
	captures chan request

	wmu     sync.Mutex
	mu      sync.Mutex
	objects map[uint32]string
	pools   map[uint32][]byte
	buffers map[uint32]*fakeBuffer
	// attached is each ext frame's buffer.
	attached map[uint32]uint32
	sessions []uint32
	options  uint32
	width    int
	height   int
}

type fakeBuffer struct {
	data                  []byte
	width, height, stride int
}

// request is a capture into a buffer: an ext frame's, or a wlr-screencopy
// frame's copy, with damage or not.
type request struct {
	frame, buffer uint32
	wlr, damage   bool
}

func newCompositor(t *testing.T, ext bool, width, height int) (*compositor, *net.UnixConn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "socket")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			t.Fatal(err)
		}
		return c.(*net.UnixConn)
	}
	client, server := conn(fds[0]), conn(fds[1])
	f := &compositor{
		t: t, c: server, captures: make(chan request, 16),
		objects: map[uint32]string{1: "wl_display"}, pools: map[uint32][]byte{},
		buffers: map[uint32]*fakeBuffer{}, attached: map[uint32]uint32{},
		width: width, height: height,
	}
	globals := []string{"wl_shm", "wl_output", "zwlr_screencopy_manager_v1"}
	if ext {
		globals = append(globals, "ext_output_image_capture_source_manager_v1", "ext_image_copy_capture_manager_v1")
	}
	go f.serve(globals)
	t.Cleanup(func() { server.Close(); client.Close() })
	return f, client
}

func (f *compositor) send(id uint32, opcode uint16, args ...any) {
	msg := make([]byte, 8)
	for _, a := range args {
		switch a := a.(type) {
		case uint32:
			msg = binary.NativeEndian.AppendUint32(msg, a)
		case int:
			msg = binary.NativeEndian.AppendUint32(msg, uint32(a))
		case string:
			b := append([]byte(a), 0)
			msg = binary.NativeEndian.AppendUint32(msg, uint32(len(b)))
			msg = append(msg, b...)
			for len(msg)%4 != 0 {
				msg = append(msg, 0)
			}
		}
	}
	binary.NativeEndian.PutUint32(msg, id)
	binary.NativeEndian.PutUint32(msg[4:], uint32(len(msg))<<16|uint32(opcode))
	f.wmu.Lock()
	defer f.wmu.Unlock()
	f.c.Write(msg)
}

func (f *compositor) serve(globals []string) {
	var in []byte
	var fds []int
	buf, oob := make([]byte, 4096), make([]byte, 256)
	for {
		for len(in) >= 8 && len(in) >= int(binary.NativeEndian.Uint32(in[4:])>>16) {
			size := int(binary.NativeEndian.Uint32(in[4:]) >> 16)
			id := binary.NativeEndian.Uint32(in)
			opcode := uint16(binary.NativeEndian.Uint32(in[4:]))
			body := in[8:size]
			in = in[size:]
			fds = f.handle(globals, id, opcode, body, fds)
		}
		n, oobn, _, _, err := f.c.ReadMsgUnix(buf, oob)
		if err != nil || n == 0 {
			close(f.captures)
			return
		}
		if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
			for _, m := range msgs {
				got, _ := syscall.ParseUnixRights(&m)
				fds = append(fds, got...)
			}
		}
		in = append(in, buf[:n]...)
	}
}

func word(body []byte, i int) uint32 { return binary.NativeEndian.Uint32(body[4*i:]) }

func (f *compositor) handle(globals []string, id uint32, opcode uint16, body []byte, fds []int) []int {
	f.mu.Lock()
	iface := f.objects[id]
	f.mu.Unlock()
	switch {
	case iface == "wl_display" && opcode == 0: // sync
		f.send(word(body, 0), 0, uint32(0))
	case iface == "wl_display" && opcode == 1: // get_registry
		f.mu.Lock()
		f.objects[word(body, 0)] = "wl_registry"
		f.mu.Unlock()
		for i, g := range globals {
			f.send(word(body, 0), 0, uint32(i+1), g, uint32(3))
		}
	case iface == "wl_registry" && opcode == 0: // bind
		name := word(body, 0)
		n := int(word(body, 1))
		rest := body[8+(n+3)&^3:]
		f.mu.Lock()
		f.objects[word(rest, 1)] = globals[name-1]
		f.mu.Unlock()
	case iface == "wl_shm" && opcode == 0: // create_pool
		fd := fds[0]
		fds = fds[1:]
		data, err := syscall.Mmap(fd, 0, int(word(body, 1)), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
		syscall.Close(fd)
		if err != nil {
			f.t.Error(err)
		}
		f.mu.Lock()
		f.objects[word(body, 0)] = "wl_shm_pool"
		f.pools[word(body, 0)] = data
		f.mu.Unlock()
	case iface == "wl_shm_pool" && opcode == 0: // create_buffer
		f.mu.Lock()
		f.objects[word(body, 0)] = "wl_buffer"
		f.buffers[word(body, 0)] = &fakeBuffer{
			data:  f.pools[id][word(body, 1):],
			width: int(word(body, 2)), height: int(word(body, 3)), stride: int(word(body, 4)),
		}
		f.mu.Unlock()
	case iface == "wl_buffer" && opcode == 0: // destroy
		f.mu.Lock()
		delete(f.buffers, id)
		f.mu.Unlock()
	case iface == "ext_output_image_capture_source_manager_v1" && opcode == 0:
		f.mu.Lock()
		f.objects[word(body, 0)] = "source"
		f.mu.Unlock()
	case iface == "ext_image_copy_capture_manager_v1" && opcode == 0: // create_session
		f.mu.Lock()
		f.objects[word(body, 0)] = "session"
		f.sessions = append(f.sessions, word(body, 0))
		f.options = word(body, 2)
		f.mu.Unlock()
		f.constraints(word(body, 0))
	case iface == "session" && opcode == 0: // create_frame
		f.mu.Lock()
		f.objects[word(body, 0)] = "frame"
		f.mu.Unlock()
	case iface == "frame" && opcode == 1: // attach_buffer
		f.mu.Lock()
		f.attached[id] = word(body, 0)
		f.mu.Unlock()
	case iface == "frame" && opcode == 3: // capture
		f.mu.Lock()
		b := f.attached[id]
		f.mu.Unlock()
		f.captures <- request{frame: id, buffer: b}
	case iface == "zwlr_screencopy_manager_v1" && opcode == 0: // capture_output
		frame := word(body, 0)
		f.mu.Lock()
		f.objects[frame] = "scframe"
		w, h := f.width, f.height
		f.mu.Unlock()
		f.send(frame, 0, wayland.FormatXRGB8888, w, h, w*4)
		f.send(frame, 6) // buffer_done
	case iface == "scframe" && (opcode == 0 || opcode == 2): // copy, copy_with_damage
		f.captures <- request{frame: id, buffer: word(body, 0), wlr: true, damage: opcode == 2}
	}
	return fds
}

func (f *compositor) constraints(session uint32) {
	f.mu.Lock()
	w, h := f.width, f.height
	f.mu.Unlock()
	f.send(session, 0, w, h)                   // buffer_size
	f.send(session, 1, wayland.FormatXRGB8888) // shm_format
	f.send(session, 1, wayland.FormatARGB8888) // shm_format
	f.send(session, 4)                         // done
}

// capture waits for the next capture.
func (f *compositor) capture() request {
	f.t.Helper()
	select {
	case r, ok := <-f.captures:
		if !ok {
			f.t.Fatal("the capturer closed the connection")
		}
		return r
	case <-time.After(5 * time.Second):
		f.t.Fatal("no capture came")
	}
	return request{}
}

// ready fills the capture's buffer with v and reports it ready.
func (f *compositor) ready(r request, v byte) {
	f.mu.Lock()
	b := f.buffers[r.buffer]
	f.mu.Unlock()
	if b == nil {
		f.t.Fatalf("capture into buffer %d, which is gone", r.buffer)
	}
	for i := range b.data[:b.stride*b.height] {
		b.data[i] = v
	}
	if r.wlr {
		f.send(r.frame, 2, uint32(0), uint32(0), uint32(0))
	} else {
		f.send(r.frame, 3)
	}
}

func (f *compositor) fail(r request, reason uint32) {
	if r.wlr {
		f.send(r.frame, 3)
	} else {
		f.send(r.frame, 4, reason)
	}
}

// resize sends sessions the constraints of a new mode.
func (f *compositor) resize(width, height int) {
	f.mu.Lock()
	f.width, f.height = width, height
	sessions := f.sessions
	f.mu.Unlock()
	for _, s := range sessions {
		f.constraints(s)
	}
}

func (f *compositor) buffersHeld() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.buffers)
}

// fakeCapturer returns a capturer whose connections go to new fake
// compositors, which it sends on the channel.
func fakeCapturer(t *testing.T, ext bool, width, height int) (*wlCapturer, chan *compositor) {
	made := make(chan *compositor, 4)
	c := &wlCapturer{connect: func() (*wayland.Conn, error) {
		f, client := newCompositor(t, ext, width, height)
		made <- f
		return wayland.Open(client)
	}}
	return c, made
}

// started opens c's stream and returns its compositor.
func started(t *testing.T, c *wlCapturer, made chan *compositor) *compositor {
	t.Helper()
	s, err := c.open()
	if err != nil {
		t.Fatal(err)
	}
	c.s = s
	return <-made
}

func next(t *testing.T, c *wlCapturer) *Frame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	f, err := c.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return f.(*Frame)
}

func check(t *testing.T, f *Frame, width, height int, v byte) {
	t.Helper()
	if f.Format != codec.BGRA || f.Width != width || f.Height != height || f.Data[0] != v {
		t.Errorf("frame is %v %dx%d of %d, want BGRA %dx%d of %d", f.Format, f.Width, f.Height, f.Data[0], width, height, v)
	}
}

func TestExtNewestFrame(t *testing.T) {
	c, made := fakeCapturer(t, true, 64, 48)
	defer c.stop()
	go func() {
		f := <-made
		f.ready(f.capture(), 1)
		r := f.capture()
		// Two frames come before Next asks: the second replaces the first.
		f.ready(r, 2)
		f.ready(f.capture(), 3)
		f.capture()
		if n := f.buffersHeld(); n > slots {
			t.Errorf("the capturer holds %d buffers, want at most %d", n, slots)
		}
		made <- f
	}()
	first := next(t, c)
	check(t, first, 64, 48, 1)
	f := <-made
	waitFor(t, func() bool { return f.buffersHeld() == slots })
	newest := next(t, c)
	check(t, newest, 64, 48, 3)
	first.Done()
	newest.Done()
	if f.options != 0 {
		t.Errorf("the session's options are %d, want the cursor left out", f.options)
	}
}

func TestExtModeChange(t *testing.T) {
	c, made := fakeCapturer(t, true, 64, 48)
	defer c.stop()
	f := started(t, c, made)
	f.ready(f.capture(), 1)
	next(t, c).Done()
	r := f.capture()
	// An odd mode: the frame is cropped to even sizes for the encoder.
	f.resize(81, 61)
	f.fail(r, wayland.FailedBufferConstraints)
	r = f.capture()
	f.ready(r, 2)
	got := next(t, c)
	check(t, got, 80, 60, 2)
	if got.Stride != 81*4 {
		t.Errorf("the frame's stride is %d, want %d", got.Stride, 81*4)
	}
	got.Done()

	// Constraints that come after the capture failed.
	r = f.capture()
	f.fail(r, wayland.FailedBufferConstraints)
	f.resize(32, 24)
	f.ready(f.capture(), 3)
	check(t, next(t, c), 32, 24, 3)
}

func TestExtStoppedReopens(t *testing.T) {
	c, made := fakeCapturer(t, true, 64, 48)
	defer c.stop()
	f := started(t, c, made)
	f.ready(f.capture(), 1)
	next(t, c).Done()
	f.fail(f.capture(), wayland.FailedStopped)
	go func() {
		f := <-made
		f.ready(f.capture(), 7)
	}()
	check(t, next(t, c), 64, 48, 7)
}

func TestExtPaintsCursor(t *testing.T) {
	c, made := fakeCapturer(t, true, 64, 48)
	c.paintCursor = true
	defer c.stop()
	f := started(t, c, made)
	f.ready(f.capture(), 1)
	next(t, c).Done()
	if f.options != wayland.CopyPaintCursors {
		t.Errorf("the session's options are %d, want the cursor painted", f.options)
	}
}

func TestScreencopy(t *testing.T) {
	c, made := fakeCapturer(t, false, 64, 48)
	defer c.stop()
	f := started(t, c, made)
	r := f.capture()
	if r.damage {
		t.Error("the first capture waits for damage")
	}
	f.ready(r, 4)
	check(t, next(t, c), 64, 48, 4)
	r = f.capture()
	if !r.damage {
		t.Error("a later capture copies without waiting for damage")
	}
	f.resize(32, 24)
	f.ready(r, 5)
	next(t, c).Done()
	f.ready(f.capture(), 6)
	check(t, next(t, c), 32, 24, 6)
}

func TestNextEndsWithContext(t *testing.T) {
	c, made := fakeCapturer(t, true, 64, 48)
	f := started(t, c, made)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		f.capture()
		cancel()
	}()
	if _, err := c.Next(ctx); err != context.Canceled {
		t.Errorf("Next returned %v, want it canceled", err)
	}
	if _, err := c.Next(ctx); err != context.Canceled || c.s != nil {
		t.Errorf("Next after the session returned %v, open %v", err, c.s != nil)
	}
	for range f.captures {
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}
