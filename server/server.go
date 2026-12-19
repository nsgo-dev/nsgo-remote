package server

import (
	"cmp"
	"context"
	"errors"
	"io"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oneo-me/nsgo-remote/internal/adapt"
	"github.com/oneo-me/nsgo-remote/internal/transfer"
	"github.com/oneo-me/nsgo-remote/internal/wire"
)

// Frame is a captured picture. The session passes it from the Capturer to
// the Encoder unread, so the two agree on what it holds, such as a texture
// the encoder reads in place.
type Frame interface {
	Size() (width, height int)
	// Time is when the frame was captured.
	Time() time.Time
}

// Capturer delivers frames of the display.
type Capturer interface {
	// Next returns the newest frame since the last one it returned, waiting
	// until the screen changes or ctx is done.
	Next(ctx context.Context) (Frame, error)
}

// Encoders makes encoders for the session's codec and picture size.
type Encoders interface {
	// Codecs are the codecs it encodes, by FFmpeg's names such as h264, best
	// first.
	Codecs() []string
	New(codec string, width, height int) (Encoder, error)
}

// Encoder turns frames of one size into access units, tuned for latency
// with no B-frames: each frame encodes to one unit.
type Encoder interface {
	// Encode returns frame's access unit and whether it is a keyframe; key
	// asks for one. A nil unit sends nothing.
	Encode(frame Frame, key bool) (unit []byte, keyframe bool, err error)
	Close() error
}

// BitRateEncoder is an optional interface an Encoder may implement to follow
// the link with its bit rate: the session lowers it while the stream falls
// behind and raises it back, never above the rate the encoder opened at, as
// the stream clears. Without it, the session follows with the frame rate
// alone.
type BitRateEncoder interface {
	// MaxBitRate is the bit rate the encoder opened at, in bits per second.
	MaxBitRate() int
	SetBitRate(bps int) error
}

// Buttons are the pointer's pressed buttons.
type Buttons uint8

const (
	ButtonLeft Buttons = 1 << iota
	ButtonRight
	ButtonMiddle
	ButtonBack
	ButtonForward
)

// Injector injects the client's input into the server's session, in order.
// Positions are in the picture's pixels.
type Injector interface {
	// Key presses or releases a key by its USB HID usage on the keyboard
	// page.
	Key(usage uint16, down bool)
	Text(text string)
	Pointer(x, y int, buttons Buttons)
	// Wheel scrolls by 120ths of a notch: a positive dy up, as a wheel turned
	// away from the user, and a positive dx right.
	Wheel(dx, dy int)
}

// PointerDeltaInjector is an optional interface an Injector may implement to
// move the pointer as a mouse does, by dx and dy of a mouse's counts, which
// clients send as their own mouse moved that many pixels, without placing it, so a game that hides the cursor and warps it back
// reads the motion. The pressed buttons change after the move, as Pointer's
// do. A server announces it to clients, which send deltas only then.
type PointerDeltaInjector interface {
	PointerDelta(dx, dy int, buttons Buttons)
}

// ReleaseInjector is an optional interface an Injector may implement to
// release every key and pointer button it pressed and has not released. A
// session calls it once its input stops, before Serve returns, so a session
// that ends while the client holds them, as a broken stream, missed
// heartbeats or a killed client end it, leaves none held on the server.
type ReleaseInjector interface {
	ReleaseAll()
}

// SASInjector is an optional interface an Injector may implement to send the
// Secure Attention Sequence (Ctrl+Alt+Del).
type SASInjector interface {
	SendSAS()
}

// AuthRequest asks the connected client for credentials to access a locked
// desktop.
type AuthRequest struct {
	NeedUsername bool
	Message      string
}

// AuthRequester asks the connected client for credentials and waits for the
// reply or ctx cancellation.
type AuthRequester func(ctx context.Context, req AuthRequest) (username, password string, err error)

// AuthAware is an optional interface a Capturer, Injector or Cursor may
// implement to receive the running session's AuthRequester. Passing nil
// signals that the session has ended.
type AuthAware interface {
	SetAuthRequester(AuthRequester)
}

// Display follows the client's view with the display's modes.
type Display interface {
	// Follow sets the mode closest to a view of width × height physical
	// pixels at scale, journaling the old mode before the first change.
	Follow(width, height int, scale float64) error
	// Restore sets back every mode in the journal and clears it.
	Restore() error
}

// DisplayFollower is an optional interface a Display may implement to follow
// the view with one display of several, the one a session shows, by the ID
// Displays lists it under. Without it, only the primary display follows.
type DisplayFollower interface {
	// FollowDisplay sets display id's mode closest to a view of width ×
	// height physical pixels at scale, journaling its old mode before its
	// first change.
	FollowDisplay(id string, width, height int, scale float64) error
}

// AllDisplays is the ID that shows every display at once, side by side as
// the server's system arranges them.
const AllDisplays = wire.AllDisplays

// DisplayInfo is one of the server's displays: Width × Height is its mode in
// physical pixels, and X, Y its place in the picture of all displays.
type DisplayInfo struct {
	ID, Name      string
	X, Y          int
	Width, Height int
	Scale         float64
	Primary       bool
}

// Displays lists the server's displays and chooses which the session's
// Capturer, Injector and Cursor show: they share the choice, as the
// backends of one system do.
type Displays interface {
	// Displays returns the displays, by IDs that name them across
	// processes.
	Displays() ([]DisplayInfo, error)
	// Show shows display id, the primary one for "", or every display for
	// AllDisplays, failing for a display it does not list.
	Show(id string) error
}

// Cursor reports the cursor's shape and position.
type Cursor interface {
	// Next returns the cursor's state once it changes, or when ctx is done.
	Next(ctx context.Context) (CursorState, error)
}

// CursorState is the cursor's position in the picture's pixels, and its
// shape when that changed.
type CursorState struct {
	Shape   *CursorShape
	X, Y    int
	Visible bool
}

// CursorShape is the cursor's picture in straight RGBA rows, and its hot
// spot.
type CursorShape struct {
	Width, Height, HotX, HotY int
	Pixels                    []byte
}

// Config is what a server's sessions capture, encode, inject and set
// through. Cursor may be nil.
type Config struct {
	Capturer Capturer
	Encoders Encoders
	Injector Injector
	Display  Display
	Cursor   Cursor
	// SendSAS, when set, handles a client's Secure Attention Sequence
	// (Ctrl+Alt+Del) request instead of Injector's SASInjector method.
	SendSAS func()
	// Clipboard, when set, keeps the session's clipboard and the client's
	// in step.
	Clipboard Clipboard
	// Files, when set, takes the files the client sends.
	Files *Files
	// OnTransfer, when set, hears the progress of each file transfer from
	// the session's goroutines. It must not block.
	OnTransfer func(Transfer)
	// Displays, when set, lets a client list the displays and choose one,
	// or all; without it, or with a client from before displays, sessions
	// show the primary display.
	Displays Displays
	// Audio, when set, captures the sound the system plays, which sessions
	// send to clients that play it.
	Audio AudioSource
	// AudioEncoder, when set, opens the sound's encoder in place of
	// NewOpusEncoder.
	AudioEncoder func() (AudioEncoder, error)
}

type (
	// VersionError reports a client without a protocol version in common.
	VersionError = wire.VersionError
	// ClosedError reports why the client ended the session.
	ClosedError = wire.ClosedError
)

var (
	// ErrBusy reports a stream refused because a session was running.
	ErrBusy = errors.New("server: a session is already running")
	// ErrNoCodec reports a client that decodes none of the server's codecs.
	ErrNoCodec = errors.New("server: no codec in common with the client")
	// ErrTimeout reports a client that missed its heartbeats.
	ErrTimeout = wire.ErrTimeout
)

// Server serves one client at a time.
type Server struct {
	cfg  Config
	busy atomic.Bool
	// cur is the running session once its transfers started.
	cur atomic.Pointer[session]
}

// New returns a server on cfg.
func New(cfg Config) *Server { return &Server{cfg: cfg} }

// Serve runs a session on stream until either end closes it, the stream
// breaks, the client misses its heartbeats or ctx is done, then restores the
// display. It refuses a stream with ErrBusy while another session runs. It
// returns nil when the client closed the session, and closes stream.
func (s *Server) Serve(ctx context.Context, stream io.ReadWriteCloser) (err error) {
	if !s.busy.CompareAndSwap(false, true) {
		wire.Refuse(stream, ErrBusy.Error())
		return ErrBusy
	}
	defer s.busy.Store(false)
	codecs := s.cfg.Encoders.Codecs()
	caps := s.cfg.caps()
	if _, ok := s.cfg.Injector.(PointerDeltaInjector); ok {
		caps |= wire.CapPointerDelta
	}
	if s.cfg.Displays != nil {
		caps |= wire.CapDisplays
	}
	if s.cfg.Audio != nil {
		caps |= wire.CapAudio
	}
	conn, hello, err := wire.Open(stream, wire.Hello{Codecs: codecs, Capabilities: caps}, wire.DefaultHeartbeats)
	if err != nil {
		return err
	}
	defer func() {
		if rerr := s.cfg.Display.Restore(); rerr != nil {
			err = errors.Join(err, rerr)
		}
	}()
	codec, ok := wire.ChooseCodec(codecs, hello.Codecs)
	if !ok {
		conn.Close(ErrNoCodec.Error())
		return ErrNoCodec
	}
	ss := &session{srv: s, cfg: &s.cfg, conn: conn, codec: codec, peer: hello.Capabilities}
	return ss.run(ctx, hello.View)
}

// session is one client's session.
type session struct {
	srv   *Server
	cfg   *Config
	conn  *wire.Conn
	codec string
	peer  wire.Capabilities // the client's features
	// keyframe asks the encoder for a keyframe: the client asked, or the
	// send queue dropped a unit the next ones would reference.
	keyframe atomic.Bool

	endOnce sync.Once
	err     error
	cancel  context.CancelFunc

	authCallMu sync.Mutex
	authMu     sync.Mutex
	authWait   chan wire.AuthResponse

	files    *transfer.Manager
	clip     *transfer.ClipboardSync
	clipDone chan struct{}

	// dispMu guards the display shown, by ID or AllDisplays with "" for
	// the primary one, the last view and the last display list sent.
	dispMu sync.Mutex
	shown  string
	view   wire.View
	sent   *wire.DisplayList
}

// end ends the session with err, unless it has already ended.
func (s *session) end(err error) {
	s.endOnce.Do(func() {
		s.err = err
		s.cancel()
	})
}

func (s *session) setAuthRequester(fn AuthRequester) {
	if a, ok := s.cfg.Capturer.(AuthAware); ok {
		a.SetAuthRequester(fn)
	}
	if a, ok := s.cfg.Injector.(AuthAware); ok {
		a.SetAuthRequester(fn)
	}
	if a, ok := s.cfg.Cursor.(AuthAware); ok {
		a.SetAuthRequester(fn)
	}
}

func (s *session) requestAuth(ctx context.Context, req AuthRequest) (string, string, error) {
	s.authCallMu.Lock()
	defer s.authCallMu.Unlock()

	ch := make(chan wire.AuthResponse, 1)
	s.authMu.Lock()
	s.authWait = ch
	s.authMu.Unlock()
	defer func() {
		s.authMu.Lock()
		if s.authWait == ch {
			s.authWait = nil
		}
		s.authMu.Unlock()
	}()

	if err := s.conn.Send(&wire.AuthRequest{NeedUsername: req.NeedUsername, Message: req.Message}); err != nil {
		return "", "", err
	}
	select {
	case resp := <-ch:
		return resp.Username, resp.Password, nil
	case <-ctx.Done():
		return "", "", ctx.Err()
	case <-s.conn.Done():
		return "", "", s.conn.Err()
	}
}

func (s *session) run(parent context.Context, view wire.View) error {
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.setAuthRequester(s.requestAuth)
	defer s.setAuthRequester(nil)
	s.startTransfers(ctx, s.peer)
	s.srv.cur.Store(s)
	if s.cfg.Displays != nil {
		// A session starts on the primary display, whatever the last one
		// showed.
		s.cfg.Displays.Show("")
	}
	var workers sync.WaitGroup
	workers.Go(func() { s.receive(view) })
	workers.Go(func() { s.stream(ctx) })
	if s.cfg.Cursor != nil {
		workers.Go(func() { s.cursor(ctx) })
	}
	if s.cfg.Displays != nil && s.peer.Has(wire.CapDisplays) {
		workers.Go(func() { s.watchDisplays(ctx) })
	}
	if s.cfg.Audio != nil && s.peer.Has(wire.CapAudio) {
		workers.Go(func() { s.sound(ctx) })
	}
	select {
	case <-ctx.Done():
		s.end(parent.Err())
	case <-s.conn.Done():
		s.end(s.conn.Err())
	}
	reason := "the server stopped"
	if s.err != nil && parent.Err() == nil {
		reason = s.err.Error()
	}
	s.conn.Close(reason)
	s.srv.cur.CompareAndSwap(s, nil)
	workers.Wait()
	s.stopTransfers()
	var closed *wire.ClosedError
	if errors.As(s.err, &closed) {
		return nil
	}
	return s.err
}

// receive follows the view and injects input until the connection ends,
// then releases what the input holds.
func (s *session) receive(view wire.View) {
	inj := s.cfg.Injector
	if r, ok := inj.(ReleaseInjector); ok {
		defer r.ReleaseAll()
	}
	in := newInputQueue(inj, s.cfg.SendSAS)
	defer in.close()
	if view.Width > 0 && view.Height > 0 {
		s.follow(&view)
	}
	for {
		m, err := s.conn.Receive()
		if err != nil {
			return
		}
		switch m := m.(type) {
		case *wire.View:
			s.follow(m)
		case *wire.KeyframeRequest:
			s.keyframe.Store(true)
		case *wire.Key:
			in.push(inputEvent{kind: inputKey, usage: m.Usage, down: m.Down})
		case *wire.Text:
			in.push(inputEvent{kind: inputText, text: m.Text})
		case *wire.Pointer:
			in.push(inputEvent{kind: inputPointer, x: int(m.X), y: int(m.Y), buttons: Buttons(m.Buttons)})
		case *wire.PointerDelta:
			in.push(inputEvent{kind: inputPointerDelta, x: int(m.DX), y: int(m.DY), buttons: Buttons(m.Buttons)})
		case *wire.Wheel:
			in.push(inputEvent{kind: inputWheel, x: int(m.DX), y: int(m.DY)})
		case *wire.SAS:
			in.push(inputEvent{kind: inputSAS})
		case *wire.SelectDisplay:
			if s.cfg.Displays != nil {
				s.selectDisplay(m.ID)
			}
		case *wire.AuthResponse:
			s.authMu.Lock()
			ch := s.authWait
			s.authWait = nil
			s.authMu.Unlock()
			if ch != nil {
				ch <- *m
			}
		default:
			s.handleTransfer(m)
		}
	}
}

// follow sets the display shown for the view. A mode it cannot set leaves
// the picture at the display's mode, which the client fits to its view.
func (s *session) follow(v *wire.View) {
	s.dispMu.Lock()
	defer s.dispMu.Unlock()
	s.view = *v
	s.followShown()
}

// followShown follows the last view with the display shown, and only it:
// every display keeps its mode while all are shown, so their layout stays
// the system's. Without Displays, the Display follows with the primary one.
// The caller holds dispMu.
func (s *session) followShown() {
	v := s.view
	if v.Width == 0 || v.Height == 0 || s.shown == AllDisplays {
		return
	}
	w, h, scale := int(v.Width), int(v.Height), float64(v.Scale)
	f, ok := s.cfg.Display.(DisplayFollower)
	if !ok || s.cfg.Displays == nil {
		if s.shown == "" {
			s.cfg.Display.Follow(w, h, scale)
		}
		return
	}
	id := s.shown
	if id == "" {
		list, err := s.cfg.Displays.Displays()
		if err != nil {
			return
		}
		if id = primaryOf(list); id == "" {
			return
		}
	}
	f.FollowDisplay(id, w, h, scale)
}

// primaryOf returns the ID of list's primary display, or its first.
func primaryOf(list []DisplayInfo) string {
	for _, d := range list {
		if d.Primary {
			return d.ID
		}
	}
	if len(list) > 0 {
		return list[0].ID
	}
	return ""
}

// displayPoll is how often a session lists the displays for a change to
// tell the client, a time.Duration; tests shorten it.
var displayPoll atomic.Int64

func init() { displayPoll.Store(int64(time.Second)) }

// selectDisplay shows display id, or all of them, for the client. The
// display shown before gets back its mode, as the journal kept it, and the
// new one follows the view. The client hears the displays either way, so a
// refused choice shows it what is shown.
func (s *session) selectDisplay(id string) {
	s.dispMu.Lock()
	defer s.dispMu.Unlock()
	shown := s.shown
	if shown == "" || id == "" {
		// The primary display goes by "" until the client names it.
		if list, err := s.cfg.Displays.Displays(); err == nil {
			shown, id = cmp.Or(shown, primaryOf(list)), cmp.Or(id, primaryOf(list))
		}
	}
	if id != shown && s.cfg.Displays.Show(id) == nil {
		s.cfg.Display.Restore()
		s.shown = id
		s.followShown()
		s.keyframe.Store(true)
	}
	s.sendDisplays(true)
}

// watchDisplays tells the client the displays as the session starts and
// whenever they change.
func (s *session) watchDisplays(ctx context.Context) {
	t := time.NewTicker(time.Duration(displayPoll.Load()))
	defer t.Stop()
	for {
		s.dispMu.Lock()
		s.sendDisplays(false)
		s.dispMu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sendDisplays sends the display list when it changed since the last sent,
// or always. The caller holds dispMu.
func (s *session) sendDisplays(always bool) {
	list, err := s.cfg.Displays.Displays()
	if err != nil {
		return
	}
	m := &wire.DisplayList{Displays: make([]wire.DisplayInfo, 0, len(list)), Shown: s.shown}
	if m.Shown == "" {
		m.Shown = primaryOf(list)
	}
	for _, d := range list {
		m.Displays = append(m.Displays, wire.DisplayInfo{
			ID: d.ID, Name: d.Name, X: int32(d.X), Y: int32(d.Y),
			Width: uint32(d.Width), Height: uint32(d.Height), Scale: float32(d.Scale), Primary: d.Primary,
		})
	}
	if !always && s.sent != nil && reflect.DeepEqual(s.sent, m) {
		return
	}
	if s.conn.Send(m) == nil {
		s.sent = m
	}
}

// adaptConfig tunes how the stream follows the link; tests shorten it.
var adaptConfig adapt.Config

// stream captures, encodes and sends the picture, following the link with
// the bit rate and frame rate.
func (s *session) stream(ctx context.Context) {
	var enc Encoder
	var rate BitRateEncoder // enc's bit rate, when it can change
	var bitRate int         // the bit rate rate is at
	var width, height int
	ctrl := adapt.New(adaptConfig)
	var timer *time.Timer
	defer func() {
		if enc != nil {
			enc.Close()
		}
		if timer != nil {
			timer.Stop()
		}
	}()
	// sent is when the last picture went to the send queue.
	var sent time.Time
	for {
		// A capped frame rate waits out the interval; the capturer keeps the
		// newest frame meanwhile.
		if wait := time.Until(sent.Add(ctrl.Interval())); wait > 0 {
			if timer == nil {
				timer = time.NewTimer(wait)
			} else {
				timer.Reset(wait)
			}
			select {
			case <-timer.C:
			case <-ctx.Done():
				s.end(ctx.Err())
				return
			}
		}
		frame, err := s.cfg.Capturer.Next(ctx)
		if err != nil {
			s.end(err)
			return
		}
		if w, h := frame.Size(); enc == nil || w != width || h != height {
			if enc != nil {
				enc.Close()
				enc = nil
			}
			if enc, err = s.cfg.Encoders.New(s.codec, w, h); err != nil {
				s.end(err)
				return
			}
			width, height = w, h
			s.keyframe.Store(true)
			rate, _ = enc.(BitRateEncoder)
			bitRate = 0
			if rate != nil {
				bitRate = rate.MaxBitRate()
			}
			ctrl.SetMax(bitRate)
		}
		ctrl.Update(time.Now(), s.conn.Stats())
		if b := ctrl.BitRate(); rate != nil && b != bitRate {
			if rate.SetBitRate(b) == nil {
				bitRate = b
			} else {
				// An encoder that refuses a rate keeps its own; the frame
				// rate follows the link alone.
				rate = nil
				ctrl.SetMax(0)
			}
		}
		unit, key, err := enc.Encode(frame, s.keyframe.Swap(false))
		if err != nil {
			s.end(err)
			return
		}
		if unit == nil {
			continue
		}
		au := &wire.AccessUnit{
			Width: uint32(width), Height: uint32(height),
			Time: s.conn.Clock(frame.Time()), Key: key, Data: unit,
		}
		sent = time.Now()
		if s.conn.SendPicture(au) > 0 {
			s.keyframe.Store(true)
		}
	}
}

// cursor sends the cursor's shape and position.
func (s *session) cursor(ctx context.Context) {
	for {
		st, err := s.cfg.Cursor.Next(ctx)
		if err != nil {
			s.end(err)
			return
		}
		if sh := st.Shape; sh != nil {
			s.conn.Send(&wire.CursorShape{
				Width: uint32(sh.Width), Height: uint32(sh.Height),
				HotX: uint32(sh.HotX), HotY: uint32(sh.HotY), Pixels: sh.Pixels,
			})
		}
		s.conn.Send(&wire.CursorPosition{X: int32(st.X), Y: int32(st.Y), Visible: st.Visible})
	}
}
