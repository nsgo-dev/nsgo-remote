//go:build unix

package portal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	cur "github.com/nsgo-dev/nsgo-remote/internal/cursor"
	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
	"github.com/nsgo-dev/nsgo-remote/internal/pipewire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// session is one portal session, with its stream's newest frame and the
// cursor's state.
type session struct {
	d    *Desktop
	ctx  context.Context
	conn *dbus.Conn
	// sender is the connection's unique name as request paths spell it.
	sender string
	handle dbus.ObjectPath
	node   uint32
	// size is the stream's size in the portal's coordinates, if it says.
	size [2]int
	// factor turns the picture's pixels into the portal's logical units,
	// 0 until known.
	factor float64

	// mappingID names the stream's region among EIS's.
	mappingID string
	// viewOnly says the user let no input in.
	viewOnly  bool
	inputOnce sync.Once
	tellOnce  sync.Once
	// lastKey is when the last key or committed text was sent, in Unix
	// nanoseconds.
	lastKey atomic.Int64

	done          chan struct{}
	once          sync.Once
	sessionCtx    context.Context
	sessionCancel context.CancelFunc

	mu sync.Mutex
	// answered is closed once the portal answered the last call, nil
	// before the first.
	answered chan struct{}
	stream   stream
	eis      eisInput
	err      error
	closed   bool
	format   pipewire.Format
	// pictured says a picture came.
	pictured bool
	// newest is the frame Next has not taken; free are buffers frames gave
	// back.
	newest *capture.Frame
	free   chan []byte
	wake   chan struct{}

	// prev holds the last emitted raw frame on the PipeWire thread so
	// identical frames (such as software cursor damage in cursorMetadata
	// mode) are skipped without waking the encoder.
	prev    []byte
	prevW   int
	prevH   int
	prevFmt uint32

	cursor     server.CursorState
	shape      *server.CursorShape
	hidden     bool
	cursorNew  bool
	cursorWake chan struct{}

	clipMu       sync.Mutex
	clipEnabled  bool
	clipOwner    bool
	clipGen      uint64
	clipTypes    []string
	clipOwn      server.ClipboardContent
	clipOffers   map[string][]byte
	ownerCh      <-chan *dbus.Message
	transferCh   <-chan *dbus.Message
	stopOwner    func()
	stopTransfer func()
}

var errClosed = errors.New("portal: the session closed")

func newSession(d *Desktop, ctx context.Context, conn *dbus.Conn) *session {
	sctx, scancel := context.WithCancel(ctx)
	return &session{
		d: d, ctx: ctx, conn: conn,
		sender:        strings.ReplaceAll(strings.TrimPrefix(conn.Unique(), ":"), ".", "_"),
		done:          make(chan struct{}),
		sessionCtx:    sctx,
		sessionCancel: scancel,
		free:          make(chan []byte, 4),
		wake:          make(chan struct{}, 1),
		cursorWake:    make(chan struct{}, 1),
	}
}

// request calls a portal method whose last argument is its options, and
// returns the results of the request's response. Only Start, which asks the
// user, may take as long as it likes.
func (s *session) request(ctx context.Context, iface, method, sig string, args ...any) (map[string]any, error) {
	if method != "Start" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, s.d.callWait, errNoAnswer)
		defer cancel()
	}
	tok := token()
	path := dbus.ObjectPath(fmt.Sprintf("%s/request/%s/%s", objectPath, s.sender, tok))
	responses, stop, err := s.conn.Subscribe(ctx, dbus.Match{Sender: busName, Path: path, Interface: requestIface, Member: "Response"})
	if err != nil {
		return nil, err
	}
	defer stop()
	args[len(args)-1].(map[string]any)["handle_token"] = tok
	if _, err := s.call(ctx, objectPath, iface, method, sig, args...); err != nil {
		return nil, fmt.Errorf("portal: %s.%s: %w", iface, method, err)
	}
	select {
	case m, ok := <-responses:
		if !ok {
			return nil, errors.New("portal: the bus connection closed")
		}
		var code uint32
		var results map[string]any
		if len(m.Body) == 2 {
			code, _ = m.Body[0].(uint32)
			results, _ = m.Body[1].(map[string]any)
		}
		switch code {
		case 0:
			return results, nil
		case 1:
			return nil, ErrDeclined
		}
		return nil, fmt.Errorf("portal: %s.%s failed", iface, method)
	case <-ctx.Done():
		// Dismiss the dialog the request may show.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.d.answerWait)
		defer cancel()
		s.call(cctx, path, requestIface, "Close", "")
		return nil, context.Cause(ctx)
	}
}

// answerWait bounds how long a session that ends as it opens holds up its
// caller for the portal's answer to the last call.
const answerWait = 2 * time.Second

// openWait bounds OpenPipeWireRemote, which asks nobody anything. The portal
// holds the session's lock as it handles it, waiting for its own main thread,
// which takes that lock when any client leaves the bus: then both wait for
// three 25-second timeouts. Other calls outlast one, with probeTimeout.
const openWait = 5 * time.Second

// errNoAnswer reports a portal that took a call and does not answer it.
var errNoAnswer = errors.New("the desktop portal does not answer")

// call calls a portal method of the session, unless ctx is done or the
// session closed. Once ctx is done, or the portal took too long, it returns
// without the answer, for which close then waits: GNOME's portal also blocks
// when a session closes while it handles OpenPipeWireRemote.
func (s *session) call(ctx context.Context, path dbus.ObjectPath, iface, method, sig string, args ...any) (*dbus.Message, error) {
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	ctx, cancel := context.WithTimeoutCause(ctx, s.d.callWait, errNoAnswer)
	defer cancel()
	type reply struct {
		m   *dbus.Message
		err error
	}
	replies, answered := make(chan reply), make(chan struct{})
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errClosed
	}
	s.answered = answered
	s.mu.Unlock()
	go func() {
		defer close(answered)
		m, err := s.conn.Call(context.Background(), busName, path, iface, method, sig, args...)
		select {
		case replies <- reply{m, err}:
		case <-ctx.Done():
			if m != nil {
				m.CloseFDs()
			}
		}
	}()
	select {
	case r := <-replies:
		return r.m, r.err
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// watchClosed ends the session when the desktop closes it, as when the user
// stops sharing.
func (s *session) watchClosed(ctx context.Context) error {
	closed, stop, err := s.conn.Subscribe(ctx, dbus.Match{Sender: busName, Path: s.handle, Interface: sessionIface, Member: "Closed"})
	if err != nil {
		return err
	}
	go func() {
		defer stop()
		select {
		case _, ok := <-closed:
			if ok {
				s.end(errors.New("portal: the desktop closed the session"))
			} else {
				s.end(errors.New("portal: the bus connection closed"))
			}
		case <-s.done:
		}
	}()
	return nil
}

// notifyTimeout bounds how long a notification waits for the portal.
const notifyTimeout = 2 * time.Second

// notify sends a RemoteDesktop notification with the session's handle and
// no options before args, and waits for the portal to take it:
// xdg-desktop-portal handles calls on a pool of threads, so notifications
// sent without waiting reach the desktop out of order, a key's release
// before its press.
func (s *session) notify(method, sig string, args ...any) {
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	s.conn.Call(ctx, busName, objectPath, remoteDesktop, method, "oa{sv}"+sig, append([]any{s.handle, map[string]any{}}, args...)...)
}

// toStream returns a position in the picture's pixels in the portal's
// coordinates of the stream.
func (s *session) toStream(x, y float64) (float64, float64) {
	if !s.d.logicalInput {
		return x, y
	}
	s.mu.Lock()
	f := s.factor
	s.mu.Unlock()
	if f <= 0 {
		return x, y
	}
	return x * f, y * f
}

// end ends the session with err, unless it ended; Next and the cursor
// return it.
func (s *session) end(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
	s.once.Do(func() {
		s.sessionCancel()
		close(s.done)
	})
	signal(s.wake)
	signal(s.cursorWake)
}

// connectInput connects to EIS, once in a session and where the portal
// offers it, and waits a moment for its devices, unless ctx is done.
func (s *session) connectInput(ctx context.Context) {
	s.inputOnce.Do(func() {
		d := s.d
		if s.viewOnly || d.canEIS == nil || d.openEIS == nil || !d.canEIS() {
			return
		}
		reply, err := s.call(ctx, objectPath, remoteDesktop, "ConnectToEIS", "oa{sv}", s.handle, map[string]any{})
		if err != nil || len(reply.Body) != 1 {
			return
		}
		fd, ok := reply.Body[0].(dbus.UnixFD)
		if !ok {
			return
		}
		eis, err := d.openEIS(ctx, int(fd), s.mappingID)
		if err != nil {
			return
		}
		s.mu.Lock()
		closed := s.closed
		if !closed {
			s.eis = eis
		}
		s.mu.Unlock()
		if closed {
			eis.Close()
		}
	})
}

// input returns the session's EIS, or nil where input goes through the
// portal's notifications. It connects it for the first input of a session
// that opened while the host was read-only.
func (s *session) input() eisInput {
	eis, _, _ := s.inputWithSize()
	return eis
}

// inputWithSize is input with the picture's size.
func (s *session) inputWithSize() (eisInput, int, int) {
	s.connectInput(s.sessionCtx)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eis, s.format.Width, s.format.Height
}

// close stops the stream and closes the portal's session and the
// connection, once the portal has answered the last call that opens it; a
// portal that takes longer than answerWait has them closed when it has.
func (s *session) close() {
	s.end(errClosed)
	s.stopClipboard()
	s.mu.Lock()
	st := s.stream
	s.stream = nil
	eis := s.eis
	s.eis = nil
	s.closed = true
	answered := s.answered
	if f := s.newest; f != nil {
		s.newest = nil
		f.Done()
	}
	s.mu.Unlock()
	if eis != nil {
		eis.Close()
	}
	if st != nil {
		st.Close()
	}
	leave := func() {
		if s.handle != "" {
			s.conn.Notify(busName, s.handle, sessionIface, "Close", "")
		}
		s.conn.Close()
	}
	if answered != nil {
		t := time.NewTimer(s.d.answerWait)
		defer t.Stop()
		select {
		case <-answered:
		case <-t.C:
			go func() {
				<-answered
				leave()
			}()
			return
		}
	}
	leave()
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// frameEqual reports whether packed prev (row bytes per line) equals data
// (stride bytes per line) across h rows.
func frameEqual(prev, data []byte, row, stride, h int) bool {
	if stride == row {
		return bytes.Equal(prev, data[:row*h])
	}
	for y := range h {
		if !bytes.Equal(prev[y*row:(y+1)*row], data[y*stride:y*stride+row]) {
			return false
		}
	}
	return true
}

// frame copies a picture from the stream's thread into a buffer of its own,
// in place of one Next has not taken. When the cursor is sent apart as
// metadata, frames byte-identical to the previous emitted picture are
// skipped so software cursor damage never wakes the video encoder.
func (s *session) frame(f pipewire.Format, data []byte, stride int) {
	w, h := f.Width&^1, f.Height&^1
	if w <= 0 || h <= 0 {
		return
	}
	row := w * 4
	if s.d.cursorMode == cursorMetadata && s.prevW == w && s.prevH == h && s.prevFmt == f.Format && len(s.prev) == row*h {
		if frameEqual(s.prev, data, row, stride, h) {
			return
		}
	}

	s.mu.Lock()
	s.format = f
	s.pictured = true
	if s.factor == 0 && s.size[0] > 0 {
		// The scale stays as the mode follows, so the first frame's ratio
		// holds for the session.
		s.factor = float64(s.size[0]) / float64(f.Width)
	}
	old := s.newest
	s.newest = nil
	closed := s.closed
	s.mu.Unlock()
	if old != nil {
		old.Done()
	}
	if closed {
		return
	}
	var buf []byte
	select {
	case buf = <-s.free:
	default:
	}
	if len(buf) != row*h {
		buf = make([]byte, row*h)
	}
	if stride == row {
		copy(buf, data[:row*h])
	} else {
		for y := range h {
			copy(buf[y*row:(y+1)*row], data[y*stride:])
		}
	}
	if s.d.cursorMode == cursorMetadata {
		if len(s.prev) != row*h {
			s.prev = make([]byte, row*h)
		}
		copy(s.prev, buf)
		s.prevW, s.prevH, s.prevFmt = w, h, f.Format
	}
	if f.Format == pipewire.FormatRGBx || f.Format == pipewire.FormatRGBA {
		capture.SwapRB(buf, w, h, row)
	}
	frame := capture.NewFrame(codec.Frame{Format: codec.BGRA, Width: w, Height: h, Data: buf, Stride: row}, time.Now(), func() {
		select {
		case s.free <- buf:
		default:
		}
	})
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		frame.Done()
		return
	}
	s.newest = frame
	s.mu.Unlock()
	signal(s.wake)
}

// next returns the newest frame, waiting for one until ctx is done or the
// session ends.
func (s *session) next(ctx context.Context) (server.Frame, error) {
	for {
		s.mu.Lock()
		f, err := s.newest, s.err
		s.newest = nil
		s.mu.Unlock()
		if f != nil {
			return f, nil
		}
		if err != nil {
			return nil, err
		}
		select {
		case <-s.wake:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// cursorMeta takes a buffer's cursor metadata from the stream's thread.
func (s *session) cursorMeta(c pipewire.Cursor) {
	var shape *server.CursorShape
	if b := c.Bitmap; b != nil && b.Width > 0 {
		shape = cursorShape(b)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.cursor
	switch {
	case c.Bitmap != nil && shape == nil:
		s.hidden = true
	case shape != nil:
		s.hidden = false
		s.shape = shape
	}
	st.X, st.Y = c.X, c.Y
	st.Visible = c.Visible && !s.hidden
	if shape == nil && st == s.cursor {
		return
	}
	s.cursor = st
	s.cursorNew = true
	signal(s.cursorWake)
}

// cursorShape converts a cursor bitmap, premultiplied as compositors keep
// them, into straight RGBA.
func cursorShape(b *pipewire.Bitmap) *server.CursorShape {
	pix := b.Pixels
	bgra, alpha := false, true
	switch b.Format {
	case pipewire.FormatBGRA:
		bgra = true
	case pipewire.FormatBGRx:
		bgra, alpha = true, false
	case pipewire.FormatRGBx:
		alpha = false
	case pipewire.FormatARGB, pipewire.FormatABGR:
		// Move alpha last: ARGB becomes RGBA and ABGR BGRA.
		pix = make([]byte, len(b.Pixels))
		for i := 0; i+3 < len(pix); i += 4 {
			pix[i], pix[i+1], pix[i+2], pix[i+3] = b.Pixels[i+1], b.Pixels[i+2], b.Pixels[i+3], b.Pixels[i]
		}
		bgra = b.Format == pipewire.FormatABGR
	}
	rgba, _ := cur.StraightRGBA(pix, b.Width, b.Height, b.Stride, bgra, alpha)
	return &server.CursorShape{Width: b.Width, Height: b.Height, HotX: b.HotX, HotY: b.HotY, Pixels: rgba}
}

// nextCursor returns the cursor's state once it changes, with its shape
// when that changed. It reports false once the session ends.
func (s *session) nextCursor(ctx context.Context) (server.CursorState, bool, error) {
	for {
		s.mu.Lock()
		if s.cursorNew {
			st := s.cursor
			s.cursorNew = false
			st.Shape, s.shape = s.shape, nil
			s.mu.Unlock()
			return st, true, nil
		}
		ended := s.err != nil
		s.mu.Unlock()
		if ended {
			return server.CursorState{}, false, nil
		}
		select {
		case <-s.cursorWake:
		case <-ctx.Done():
			return server.CursorState{}, false, ctx.Err()
		}
	}
}

// capturer captures the shared monitor, opening a portal session for each
// server session.
type capturer struct{ d *Desktop }

// SetInputUnused says whether sessions opened from now on leave the input
// devices alone, which can take a while to come, until their first input.
func (c *capturer) SetInputUnused(unused bool) { c.d.inputUnused.Store(unused) }

// Settle waits until the sessions of server sessions that ended are closed and
// what they took of the desktop, as the user's input method, is given back.
func (c *capturer) Settle(ctx context.Context) error { return c.d.settle(ctx) }

// maxRestarts is how many sessions in a row may be opened in place of one that
// lost its stream before the capture fails; one that sent a picture breaks the
// row.
const maxRestarts = 5

// restartPause grows with the row. It is a variable for tests.
var restartPause = 200 * time.Millisecond

func (c *capturer) Next(ctx context.Context) (server.Frame, error) {
	for {
		s, err := c.d.acquire(ctx)
		if err != nil {
			return nil, err
		}
		f, err := s.next(ctx)
		if err == nil {
			s.tellOnce.Do(func() { c.d.allowInput(!s.viewOnly) })
			return f, nil
		}
		if !errors.Is(err, pipewire.ErrStreamLost) || ctx.Err() != nil {
			return nil, err
		}
		if err := c.d.restart(s, err); err != nil {
			return nil, err
		}
	}
}

// cursor reports the cursor of the open session.
type cursor struct{ d *Desktop }

func (c *cursor) Next(ctx context.Context) (server.CursorState, error) {
	for {
		s, err := c.d.wait(ctx)
		if err != nil {
			return server.CursorState{}, err
		}
		st, ok, err := s.nextCursor(ctx)
		if err != nil || ok {
			return st, err
		}
		// The session ended; wait for the next one.
		select {
		case <-ctx.Done():
			return server.CursorState{}, ctx.Err()
		case <-c.d.waitChange(s):
		}
	}
}

// waitChange returns a channel closed once s is no longer the open session.
func (d *Desktop) waitChange(s *session) <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cur != s {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return d.changed
}
