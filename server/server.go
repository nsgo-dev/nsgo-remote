package server

import (
	"cmp"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/adapt"
	"github.com/nsgo-dev/nsgo-remote/internal/transfer"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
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

// TextTyper is an optional interface an Injector may implement to say why it
// left out some of a text, as a character no key types; a session calls it
// instead of Text, and Config.OnTextError hears the error.
type TextTyper interface {
	TypeText(text string) error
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
// Displays lists it under. Without it, only the primary display follows. See
// FixedDisplay for what else a Display may do.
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
	// OnDisplayError, when set, hears why the display could not follow the
	// controlling client's view, once until the reason changes, and nil once
	// the display follows again or that session ends. The session goes on
	// either way. It must not block or select a display.
	OnDisplayError func(err error)
	// OnTextError, when set, hears that some of a text the client typed was
	// left out, and why, without the text. It must not block.
	OnTextError func(err error)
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
	// NewOpusEncoder. Sessions go on without sound when it fails.
	AudioEncoder func() (AudioEncoder, error)
	// PrivacyScreen, when set, covers the server's own displays while the
	// controlling client asks for it. Without one, clients hear that it is
	// not available.
	PrivacyScreen PrivacyScreen
	// ReadOnly enforces read-only mode for sessions served via Serve: the
	// server announces CapReadOnly, omits CapPointerDelta and CapFiles,
	// ignores input and display-follow requests, and rejects client file
	// drops and clipboard writes.
	ReadOnly bool
	// MaxSessions bounds how many sessions may run concurrently: 0 defaults
	// to 1, positive values allow up to MaxSessions concurrent sessions, and
	// negative values allow unlimited concurrent sessions. At most one
	// non-read-only (controlling) session may be active at a time.
	MaxSessions int
}

// SessionOptions configures a single session served by Server.ServeWith.
type SessionOptions struct {
	// ReadOnly enforces read-only mode for this session regardless of
	// Config.ReadOnly or what the client announces.
	ReadOnly bool
	// OnStart, when set, is called once the handshake and codec negotiation
	// succeed and the session is attached to the server's media hubs,
	// reporting its effective read-only state.
	OnStart func(readOnly bool)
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
	// ErrEncoder reports a session that ended because its encoder did not open
	// or refused a picture. What the client shows without video still works.
	ErrEncoder = errors.New("server: the video encoder failed")
	// ErrTimeout reports a client that missed its heartbeats.
	ErrTimeout = wire.ErrTimeout
	// ErrScreenSharingUnavailable reports a session that ended because the
	// Mac is locked and its Screen Sharing, which shows the lock screen, is
	// not reachable.
	ErrScreenSharingUnavailable = errors.New("capture: macOS is locked and Screen Sharing is not reachable on 127.0.0.1:5900; " +
		"enable Screen Sharing in System Settings > General > Sharing > Screen Sharing")
)

// Server serves client sessions over caller-provided byte streams.
type Server struct {
	cfg Config

	mu         sync.Mutex
	sessions   []*session
	controller *session

	capture *captureHub
	cursor  *cursorHub
	audio   *audioHub
	clip    *clipboardHub
	limits  limits

	// dispMu guards the display shown, the controlling session's last view,
	// and the display list subscribers.
	dispMu       sync.Mutex
	shown        string
	hostSelected bool
	ctrlView     wire.View
	followErr    error // what OnDisplayError last heard
	gate         gate
	dispActive   int
	dispSubs     map[*session]*wire.DisplayList
	dispRunning  bool
	dispCancel   context.CancelFunc
	dispDone     chan struct{}
}

// New returns a server on cfg.
func New(cfg Config) *Server {
	s := &Server{
		cfg:      cfg,
		capture:  newCaptureHub(cfg.Capturer, cfg.Encoders),
		dispSubs: map[*session]*wire.DisplayList{},
	}
	if cfg.Cursor != nil {
		s.cursor = newCursorHub(cfg.Cursor)
	}
	if cfg.Audio != nil {
		s.audio = newAudioHub(cfg.Audio, cfg.AudioEncoder)
	}
	if cfg.Clipboard != nil {
		s.clip = newClipboardHub(cfg.Clipboard)
	}
	if g, ok := cfg.Injector.(InputGate); ok {
		s.gate = gateAsking
		s.capture.ended = s.ask
		g.WatchInput(s.answer)
	}
	return s
}

func (s *Server) maxSessions() int {
	if s.cfg.MaxSessions == 0 {
		return 1
	}
	return s.cfg.MaxSessions
}

func (s *Server) helloCaps(readOnly bool) wire.Capabilities {
	caps := s.cfg.caps(readOnly) | wire.CapPreferSharp | wire.CapSaveData
	if readOnly {
		caps |= wire.CapReadOnly
	} else {
		caps |= wire.CapPrivacyScreen
		if _, ok := s.cfg.Injector.(PointerDeltaInjector); ok {
			caps |= wire.CapPointerDelta
		}
	}
	if s.cfg.Displays != nil {
		caps |= wire.CapDisplays
	}
	if s.cfg.Audio != nil {
		caps |= wire.CapAudio
	}
	return caps
}

func (s *Server) hasController() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.controller != nil
}

func (s *Server) sessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func (s *Server) removeSession(ss *session) {
	s.mu.Lock()
	if i := slices.Index(s.sessions, ss); i >= 0 {
		s.sessions = slices.Delete(s.sessions, i, i+1)
	}
	if s.controller == ss {
		s.controller = nil
	}
	s.mu.Unlock()
}

// Serve runs a session on stream until either end closes it, the stream
// breaks, the client misses its heartbeats or ctx is done, then restores the
// display if this was a controlling session. It delegates to ServeWith using
// Config.ReadOnly.
func (s *Server) Serve(ctx context.Context, stream io.ReadWriteCloser) error {
	return s.ServeWith(ctx, stream, SessionOptions{ReadOnly: s.cfg.ReadOnly})
}

// ServeWith runs a session on stream with per-session options. It refuses a
// stream with ErrBusy when the session limit is reached or when another
// non-read-only session is already active. It returns nil when the client
// closed the session, and closes stream.
func (s *Server) ServeWith(ctx context.Context, stream io.ReadWriteCloser, opts SessionOptions) (err error) {
	limit := s.maxSessions()
	s.mu.Lock()
	full := limit > 0 && len(s.sessions) >= limit
	s.mu.Unlock()
	if full {
		wire.Refuse(stream, ErrBusy.Error())
		return ErrBusy
	}

	codecs := s.cfg.Encoders.Codecs()
	caps := s.helloCaps(opts.ReadOnly)

	var ss *session
	var admitted bool
	conn, hello, err := wire.Accept(stream, wire.DefaultHeartbeats, func(remote *wire.Hello) (wire.Hello, error) {
		effectiveRO := opts.ReadOnly || remote.Capabilities.Has(wire.CapReadOnly)
		s.mu.Lock()
		if limit > 0 && len(s.sessions) >= limit {
			s.mu.Unlock()
			return wire.Hello{}, ErrBusy
		}
		if !effectiveRO && s.controller != nil {
			s.mu.Unlock()
			return wire.Hello{}, ErrBusy
		}
		ss = &session{srv: s, cfg: &s.cfg, peer: remote.Capabilities, readOnly: effectiveRO, onStart: opts.OnStart, private: make(chan bool, 1)}
		s.sessions = append(s.sessions, ss)
		if !effectiveRO {
			s.controller = ss
		}
		admitted = true
		s.mu.Unlock()
		return wire.Hello{Codecs: codecs, Capabilities: caps}, nil
	})
	if err != nil {
		if admitted {
			s.removeSession(ss)
		}
		return err
	}
	defer func() {
		s.removeSession(ss)
		if !ss.readOnly {
			s.dispMu.Lock()
			s.ctrlView = wire.View{}
			s.reportFollowLocked(nil)
			var rerr error
			if s.cfg.Display != nil {
				rerr = s.cfg.Display.Restore()
			}
			s.dispMu.Unlock()
			if rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}()

	codec, ok := wire.ChooseCodec(codecs, hello.Codecs)
	if !ok {
		conn.Close(ErrNoCodec.Error())
		return ErrNoCodec
	}
	ss.conn = conn
	ss.codec = codec
	return ss.run(ctx, hello.View)
}

// Displays returns the server's displays, or errors.ErrUnsupported when the
// server has no Displays backend.
func (s *Server) Displays() ([]DisplayInfo, error) {
	if s.cfg.Displays == nil {
		return nil, errors.ErrUnsupported
	}
	return s.cfg.Displays.Displays()
}

// SelectDisplay switches the display shown by the server (an ID from Displays,
// "" for the primary display, or AllDisplays), restores and re-follows if a
// controlling session is active, broadcasts the updated DisplayList to all
// CapDisplays sessions, and forces a keyframe for all active sessions.
func (s *Server) SelectDisplay(id string) error {
	if s.cfg.Displays == nil {
		return errors.ErrUnsupported
	}
	s.dispMu.Lock()
	defer s.dispMu.Unlock()
	list, err := s.cfg.Displays.Displays()
	if err != nil {
		return err
	}
	shown := cmp.Or(s.shown, primaryOf(list))
	target := cmp.Or(id, primaryOf(list))
	if target != shown || s.dispActive == 0 {
		if err := s.cfg.Displays.Show(id); err != nil {
			return err
		}
		hasCtrl := s.hasController()
		if hasCtrl && s.cfg.Display != nil {
			s.cfg.Display.Restore()
		}
		s.shown = target
		if s.dispActive == 0 {
			s.hostSelected = true
		}
		s.checkLimitsLocked()
		if hasCtrl {
			s.followShownLocked()
		}
		s.capture.requestKeyframeAll()
		s.broadcastDisplaysLocked(true)
	}
	return nil
}

// session is one client's session.
type session struct {
	srv      *Server
	cfg      *Config
	conn     *wire.Conn
	codec    string
	peer     wire.Capabilities // the client's features
	readOnly bool
	onStart  func(readOnly bool)
	sharp    atomic.Bool // the client's PreferSharp
	saving   atomic.Bool // the client's SaveData
	private  chan bool   // the client's last PrivacyScreen, until it is handled

	endOnce sync.Once
	err     error
	cancel  context.CancelFunc

	authCallMu sync.Mutex
	authMu     sync.Mutex
	authWait   chan wire.AuthResponse

	files        *transfer.Manager
	clip         *transfer.ClipboardSync
	clipAttached bool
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
	if !s.readOnly {
		s.setAuthRequester(s.requestAuth)
		defer s.setAuthRequester(nil)
	}
	s.startTransfers(s.peer)
	s.srv.attachDisplay(s)
	s.srv.capture.attach(s)
	s.srv.limits.attach(s)
	if s.srv.cursor != nil {
		s.srv.cursor.attach(s)
	}
	audioAttached := s.srv.audio != nil && s.peer.Has(wire.CapAudio)
	if audioAttached {
		s.srv.audio.attach(s)
	}
	if s.onStart != nil {
		s.onStart(s.readOnly)
	}
	var workers sync.WaitGroup
	workers.Go(func() { s.receive(view) })
	workers.Go(func() { s.keepPrivate(ctx) })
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
	s.srv.limits.detach(s)
	s.srv.detachDisplay(s)
	s.srv.capture.detach(s)
	if s.srv.cursor != nil {
		s.srv.cursor.detach(s)
	}
	if audioAttached {
		s.srv.audio.detach(s)
	}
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
	var in *inputQueue
	if !s.readOnly {
		inj := s.cfg.Injector
		if r, ok := inj.(ReleaseInjector); ok {
			defer r.ReleaseAll()
		}
		if inj != nil || s.cfg.SendSAS != nil {
			in = newInputQueue(inj, s.cfg.SendSAS, s.cfg.OnTextError)
			defer in.close()
		}
		if view.Width > 0 && view.Height > 0 {
			s.follow(&view)
		}
	}
	for {
		m, err := s.conn.Receive()
		if err != nil {
			return
		}
		switch m := m.(type) {
		case *wire.View:
			if !s.readOnly {
				s.follow(m)
			}
		case *wire.KeyframeRequest:
			s.srv.capture.requestKeyframe(s.codec)
		case *wire.Key:
			if !s.readOnly && in != nil {
				in.push(inputEvent{kind: inputKey, usage: m.Usage, down: m.Down})
			}
		case *wire.Text:
			if !s.readOnly && in != nil {
				in.push(inputEvent{kind: inputText, text: m.Text})
			}
		case *wire.Pointer:
			if !s.readOnly && in != nil {
				in.push(inputEvent{kind: inputPointer, x: int(m.X), y: int(m.Y), buttons: Buttons(m.Buttons)})
			}
		case *wire.PointerDelta:
			if !s.readOnly && in != nil {
				in.push(inputEvent{kind: inputPointerDelta, x: int(m.DX), y: int(m.DY), buttons: Buttons(m.Buttons)})
			}
		case *wire.Wheel:
			if !s.readOnly && in != nil {
				in.push(inputEvent{kind: inputWheel, x: int(m.DX), y: int(m.DY)})
			}
		case *wire.SAS:
			if !s.readOnly && in != nil {
				in.push(inputEvent{kind: inputSAS})
			}
		case *wire.PreferSharp:
			s.sharp.Store(m.On)
		case *wire.SaveData:
			s.saving.Store(m.On)
		case *wire.PrivacyScreen:
			s.askPrivate(m.On)
		case *wire.SelectDisplay:
			if s.cfg.Displays != nil {
				s.srv.clientSelectDisplay(s, m.ID)
			}
		case *wire.AuthResponse:
			if !s.readOnly {
				s.authMu.Lock()
				ch := s.authWait
				s.authWait = nil
				s.authMu.Unlock()
				if ch != nil {
					ch <- *m
				}
			}
		default:
			s.handleTransfer(m)
		}
	}
}

// follow sets the display shown for the controlling session's view, or for a
// zero one gives it its own mode back. A mode it cannot set leaves the picture
// at the display's mode, which the client fits to its view, and OnDisplayError
// hears why.
func (s *session) follow(v *wire.View) {
	if s.readOnly {
		return
	}
	srv := s.srv
	srv.dispMu.Lock()
	defer srv.dispMu.Unlock()
	followed := srv.ctrlView.Width > 0 && srv.ctrlView.Height > 0
	srv.ctrlView = *v
	if (v.Width == 0 || v.Height == 0) && followed && srv.cfg.Display != nil {
		srv.reportFollowLocked(srv.cfg.Display.Restore())
		return
	}
	srv.followShownLocked()
}

// followShownLocked follows the controlling session's last view with the
// display shown, and only it: every display keeps its mode while all are
// shown, so their layout stays the system's. Without Displays, the Display
// follows with the primary one. The caller holds dispMu.
func (s *Server) followShownLocked() { s.reportFollowLocked(s.setShownLocked()) }

// reportFollowLocked tells OnDisplayError of err, unless it last heard the
// same. The caller holds dispMu.
func (s *Server) reportFollowLocked(err error) {
	last := s.followErr
	s.followErr = err
	if s.cfg.OnDisplayError == nil || err == nil && last == nil ||
		err != nil && last != nil && err.Error() == last.Error() {
		return
	}
	s.cfg.OnDisplayError(err)
}

func (s *Server) setShownLocked() error {
	if s.cfg.Display == nil {
		return nil
	}
	v := s.ctrlView
	if v.Width == 0 || v.Height == 0 || s.shown == AllDisplays || s.gate == gateAsking || s.gate == gateShut {
		return nil
	}
	w, h, scale := int(v.Width), int(v.Height), float64(v.Scale)
	f, ok := s.cfg.Display.(DisplayFollower)
	if !ok || s.cfg.Displays == nil {
		if s.shown == "" {
			return s.cfg.Display.Follow(w, h, scale)
		}
		return nil
	}
	id := s.shown
	if id == "" {
		list, err := s.cfg.Displays.Displays()
		if err != nil {
			return err
		}
		if id = primaryOf(list); id == "" {
			return errNoDisplay
		}
	}
	return f.FollowDisplay(id, w, h, scale)
}

var errNoDisplay = errors.New("server: no display to follow the view with")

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

// displayPoll is how often a server lists the displays for a change to tell
// clients, a time.Duration; tests shorten it.
var displayPoll atomic.Int64

func init() { displayPoll.Store(int64(time.Second)) }

func (s *Server) attachDisplay(ss *session) {
	s.dispMu.Lock()
	for !s.dispRunning && s.dispDone != nil {
		done := s.dispDone
		s.dispMu.Unlock()
		<-done
		s.dispMu.Lock()
	}
	first := s.dispActive == 0
	s.dispActive++
	if first && s.cfg.Displays != nil {
		if !s.hostSelected {
			// A new session starts on the primary display, whatever the last
			// one showed, unless the host explicitly selected one while idle.
			s.cfg.Displays.Show("")
			s.shown = ""
		}
		s.hostSelected = false
	}
	s.checkLimitsLocked()
	if s.cfg.Displays != nil && ss.peer.Has(wire.CapDisplays) {
		s.dispSubs[ss] = nil
		s.sendDisplaysToLocked(ss, true)
		if !s.dispRunning {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			s.dispRunning = true
			s.dispCancel = cancel
			s.dispDone = done
			go s.watchDisplays(ctx, done)
		}
	}
	s.dispMu.Unlock()
}

func (s *Server) detachDisplay(ss *session) {
	s.dispMu.Lock()
	s.dispActive--
	delete(s.dispSubs, ss)
	var cancel context.CancelFunc
	var done chan struct{}
	if len(s.dispSubs) == 0 && s.dispRunning {
		cancel, done = s.dispCancel, s.dispDone
		s.dispRunning = false
		s.dispCancel = nil
	}
	s.dispMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// clientSelectDisplay handles a client's SelectDisplay message. It is allowed
// for the controlling session or when only a single session is connected. When
// multiple read-only sessions are active without a controller, the request is
// ignored and the current DisplayList is echoed back to keep the client in
// sync.
func (s *Server) clientSelectDisplay(ss *session, id string) {
	s.mu.Lock()
	total := len(s.sessions)
	hasCtrl := s.controller != nil
	allowed := !ss.readOnly || total <= 1
	s.mu.Unlock()

	s.dispMu.Lock()
	defer s.dispMu.Unlock()
	if !allowed {
		s.sendDisplaysToLocked(ss, true)
		return
	}
	shown := s.shown
	if shown == "" || id == "" {
		// The primary display goes by "" until named.
		if list, err := s.cfg.Displays.Displays(); err == nil {
			shown, id = cmp.Or(shown, primaryOf(list)), cmp.Or(id, primaryOf(list))
		}
	}
	if id != shown && s.cfg.Displays.Show(id) == nil {
		if hasCtrl && s.cfg.Display != nil {
			s.cfg.Display.Restore()
		}
		s.shown = id
		s.checkLimitsLocked()
		if hasCtrl {
			s.followShownLocked()
		}
		s.capture.requestKeyframeAll()
		s.broadcastDisplaysLocked(true)
		return
	}
	s.sendDisplaysToLocked(ss, true)
}

// watchDisplays polls the server's displays and broadcasts changes to every
// subscribed CapDisplays session.
func (s *Server) watchDisplays(ctx context.Context, done chan struct{}) {
	defer func() {
		s.dispMu.Lock()
		if s.dispDone == done {
			s.dispRunning = false
			s.dispCancel = nil
			s.dispDone = nil
		}
		s.dispMu.Unlock()
		close(done)
	}()
	t := time.NewTicker(time.Duration(displayPoll.Load()))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.dispMu.Lock()
			s.broadcastDisplaysLocked(false)
			s.dispMu.Unlock()
		}
	}
}

func (s *Server) buildDisplayListLocked() (*wire.DisplayList, bool) {
	list, err := s.cfg.Displays.Displays()
	if err != nil {
		return nil, false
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
	return m, true
}

func (s *Server) sendDisplaysToLocked(ss *session, always bool) {
	m, ok := s.buildDisplayListLocked()
	if !ok {
		return
	}
	if !always {
		if prev := s.dispSubs[ss]; prev != nil && reflect.DeepEqual(prev, m) {
			return
		}
	}
	if ss.conn.Send(m) == nil {
		if _, sub := s.dispSubs[ss]; sub {
			s.dispSubs[ss] = m
		}
	}
}

func (s *Server) broadcastDisplaysLocked(always bool) {
	m, ok := s.buildDisplayListLocked()
	if !ok {
		return
	}
	for ss, prev := range s.dispSubs {
		if !always && prev != nil && reflect.DeepEqual(prev, m) {
			continue
		}
		if ss.conn.Send(m) == nil {
			s.dispSubs[ss] = m
		}
	}
}

// adaptConfig tunes how the stream follows the link; tests shorten it.
var adaptConfig adapt.Config
