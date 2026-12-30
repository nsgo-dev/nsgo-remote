package client

import (
	"errors"
	"image"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"

	"github.com/nsgo-dev/nsgo-remote/internal/transfer"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// Decoders makes decoders for the session's codec and picture size.
type Decoders interface {
	// Codecs are the codecs it decodes, by FFmpeg's names such as h264.
	Codecs() []string
	New(codec string, width, height int) (Decoder, error)
}

// Decoder turns access units of one picture size into pictures. A decoder
// that also has a DecodeNV12 method of codec.Decoder's form, as
// MediaDecoders' do, lets View draw the picture on the GPU without
// converting it to RGBA first; the planes of each frame must be its own,
// never written again.
type Decoder interface {
	// Decode returns the picture of unit, or nil when it has none to show
	// yet.
	Decode(unit []byte) (image.Image, error)
	Close() error
}

// nv12Decoder decodes access units into NV12 planes, as codec.Decoder does.
type nv12Decoder interface {
	DecodeNV12(unit []byte) (*codec.Frame, error)
}

// Presenter shows what the server sends. The session calls it from its
// worker, so it must not block, as a view posting to its scope does.
type Presenter interface {
	Picture(picture image.Image)
	CursorShape(shape CursorShape)
	// CursorPosition is the cursor's hot spot in the picture's pixels.
	CursorPosition(x, y int, visible bool)
}

// CursorShape is the cursor's picture in straight RGBA rows, and its hot
// spot.
type CursorShape struct {
	Width, Height, HotX, HotY int
	Pixels                    []byte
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

// AuthRequest tells the client that a locked desktop requires credentials.
type AuthRequest struct {
	NeedUsername bool
	Message      string
}

// Config is what a session decodes and presents through, and its view's
// size in physical pixels and scale as it connects.
type Config struct {
	Decoders  Decoders
	Presenter Presenter
	// OnAuth, when set, hears the server's credential requests for a locked
	// desktop from the session's receive worker; it must not block. Respond
	// through Session.Authenticate.
	OnAuth func(AuthRequest)
	// Clipboard says which way the session keeps this end's clipboard and
	// the server's in step while it lasts; both ways by default.
	Clipboard ClipboardMode
	// NoClipboard leaves the clipboards apart, as ClipboardOff does.
	NoClipboard bool
	// OnClipboard, when set, hears what is copied at the server in place of
	// this end's clipboard, which a view then neither writes nor reads: the
	// app puts it there when its user asks, and sends this end's content with
	// SendClipboard. A phone's clipboard, which other devices may share, is
	// not replaced by every copy then. Copied files stay behind. It is called
	// from the session's receive worker and must not block. Clipboard still
	// says which way copies go.
	OnClipboard func(ClipboardContent)
	// ReceiveDir returns the folder files the server sends go into, beside
	// what is there under names like "name (2).ext"; nil uses the user's
	// downloads folder, which iOS and Android lack.
	ReceiveDir func() (string, error)
	// NoReceiveFiles refuses files the server sends.
	NoReceiveFiles bool
	// OnTransfer, when set, hears the progress of each file transfer from
	// the session's goroutines; it must not block.
	OnTransfer func(Transfer)
	// OnClipboardSkip, when set, hears a clipboard copy whose files were
	// too large to send, from the session's goroutines; it must not block.
	OnClipboardSkip func(ClipboardSkip)
	// OnDisplays, when set, hears the server's displays and the one shown
	// each time it lists them, from the session's receive worker; it must
	// not block.
	OnDisplays func(DisplayList)
	// OnPrivacy, when set, hears what became of SetPrivacyScreen, and when
	// the server's privacy screen goes by itself, from the session's receive
	// worker; it must not block.
	OnPrivacy func(Privacy)
	// Codec, when set, forces the picture's codec, by FFmpeg's name such as
	// hevc: the session offers the server only it, in software too where
	// this device has no hardware for it, and fails with a CodecError when
	// either end lacks it. Empty takes the best both ends have in hardware.
	Codec string
	// NoAudio leaves the server's sound unplayed, so the server sends none.
	NoAudio bool
	// AudioDecoder, when set, opens the sound's decoder in place of
	// NewOpusDecoder.
	AudioDecoder func() (AudioDecoder, error)
	// ReadOnly connects in read-only mode: the client announces CapReadOnly,
	// sends a zero View so older servers do not resize their display, omits
	// CapFiles, and disables client-to-server clipboard sending while keeping
	// server-to-client clipboard and file reception controlled by Clipboard,
	// NoClipboard, and NoReceiveFiles.
	ReadOnly bool
	// KeepDisplay leaves the server's displays in the modes they have: the
	// session never sends its view's size for them to follow, and the view
	// fits the picture instead. A phone's shape does not rearrange the windows
	// of the computer it controls then. Other clients' sessions still choose
	// for themselves. Session.SetKeepDisplay changes it while the session
	// lasts.
	KeepDisplay   bool
	Width, Height int
	Scale         float64
	// OnLimits, when set, hears what of the session has no effect at the
	// server, as that changes, from the session's receive worker; it must not
	// block. A server that predates it says nothing.
	OnLimits func(Limits)
}

type (
	// VersionError reports a server without a protocol version in common.
	VersionError = wire.VersionError
	// ClosedError reports why the server ended or refused the session.
	ClosedError = wire.ClosedError
)

var (
	// ErrTimeout reports a server that missed its heartbeats.
	ErrTimeout = wire.ErrTimeout
	// ErrNoCodec reports a server that encodes none of the codecs this end
	// decodes.
	ErrNoCodec = errors.New("client: no codec in common with the server")
)

// CodecError reports a forced codec one end lacks.
type CodecError struct {
	// Codec is the codec forced, by FFmpeg's name.
	Codec string
	// Local says this device decodes it not; otherwise the server encodes
	// it not.
	Local bool
}

func (e *CodecError) Error() string {
	if e.Local {
		return "client: this device does not decode " + e.Codec
	}
	return "client: the server does not encode " + e.Codec
}

func (e *CodecError) Unwrap() error { return ErrNoCodec }

// offer lists the codecs the session offers: d's, or only the one forced.
func offer(d Decoders, forced string) ([]string, error) {
	codecs := d.Codecs()
	if forced == "" {
		return codecs, nil
	}
	ok := slices.Contains(codecs, forced)
	if s, soft := d.(interface{ decodes(string) bool }); soft && !ok {
		ok = s.decodes(forced)
	}
	if !ok {
		return nil, &CodecError{Codec: forced, Local: true}
	}
	return []string{forced}, nil
}

// Session is a session with a server.
type Session struct {
	cfg      Config
	conn     *wire.Conn
	codec    string
	caps     wire.Capabilities
	readOnly atomic.Bool
	frames   frameStore
	stats    statsTracker
	closing  atomic.Bool
	done     chan struct{}
	err      error

	files *transfer.Manager
	clip  *transfer.ClipboardSync
	inbox clipboardInbox

	displayMu sync.Mutex
	displays  DisplayList
	// keep is Config.KeepDisplay as it is now, followed whether a server's
	// display follows a size this session sent, and changed whether one ever
	// did. own are the displays as they were before that, by their IDs, and
	// stopGiveBack stops the wait for one to be so again.
	keep, followed, changed bool
	own                     map[string]Display
	stopGiveBack            func() bool
	limits                  atomic.Pointer[Limits]

	// audio plays the server's sound, nil with NoAudio.
	audio *audioPlayer
}

// Connect runs the handshake on stream and starts a session on it, which
// owns stream from then on. When cfg.Decoders is nil, MediaDecoders is used.
// cfg.Presenter may be nil when the session is shown through View.
func Connect(stream io.ReadWriteCloser, cfg Config) (*Session, error) {
	if cfg.Decoders == nil {
		cfg.Decoders = MediaDecoders()
	}
	codecs, err := offer(cfg.Decoders, cfg.Codec)
	if err != nil {
		stream.Close()
		return nil, err
	}
	hello := wire.Hello{
		Codecs:       codecs,
		Capabilities: wire.CapDisplays | wire.CapLimits,
	}
	if cfg.ReadOnly {
		hello.Capabilities |= wire.CapReadOnly
	} else {
		if !cfg.KeepDisplay { // servers follow no zero view
			hello.View = DisplaySize{cfg.Width, cfg.Height, cfg.Scale}.view()
		}
		hello.Capabilities |= wire.CapFiles
	}
	if cfg.NoClipboard {
		cfg.Clipboard = ClipboardOff
	}
	if cfg.ReadOnly {
		switch cfg.Clipboard {
		case ClipboardBoth:
			cfg.Clipboard = ClipboardServerToClient
		case ClipboardClientToServer:
			cfg.Clipboard = ClipboardOff
		}
	}
	switch cfg.Clipboard {
	case ClipboardBoth, ClipboardServerToClient:
		hello.Capabilities |= wire.CapClipboard
	case ClipboardClientToServer:
		hello.Capabilities |= wire.CapClipboard | wire.CapClipboardSendOnly
	}
	if cfg.receiveDir() != nil {
		hello.Capabilities |= wire.CapServerFiles
	}
	if !cfg.NoAudio {
		hello.Capabilities |= wire.CapAudio
	}
	conn, remote, err := wire.Open(stream, hello, wire.DefaultHeartbeats)
	if err != nil {
		return nil, err
	}
	// The server chooses the same codec, or ends the session for want of one.
	codec, ok := wire.ChooseCodec(remote.Codecs, hello.Codecs)
	if !ok {
		err := ErrNoCodec
		if cfg.Codec != "" {
			err = &CodecError{Codec: cfg.Codec}
		}
		conn.Close(err.Error())
		return nil, err
	}
	s := &Session{cfg: cfg, conn: conn, codec: codec, caps: remote.Capabilities, done: make(chan struct{}),
		keep: cfg.KeepDisplay, own: map[string]Display{}}
	s.followed = hello.View != (wire.View{})
	s.changed = s.followed
	if !s.CanControl() {
		s.readOnly.Store(true)
	}
	if !cfg.NoAudio {
		s.audio = newAudioPlayer(cfg.AudioDecoder)
	}
	s.startTransfers(hello.Capabilities)
	go s.receive()
	return s, nil
}

// ServerReadOnly reports whether the server announced CapReadOnly in its
// handshake, enforcing read-only mode for this session.
func (s *Session) ServerReadOnly() bool { return s.caps.Has(wire.CapReadOnly) }

// CanControl reports whether this session may send control input: true only
// when neither end negotiated CapReadOnly at handshake.
func (s *Session) CanControl() bool { return !s.cfg.ReadOnly && !s.caps.Has(wire.CapReadOnly) }

// sendsSize reports whether the session tells the server its view's size, now
// or once local read-only mode ends, so the server's display may follow it.
func (s *Session) sendsSize() bool { return s.CanControl() && !s.keepsDisplay() }

func (s *Session) keepsDisplay() bool {
	s.displayMu.Lock()
	defer s.displayMu.Unlock()
	return s.keep
}

// ReadOnly reports whether the session is currently read-only, either because
// control was not negotiated at handshake or local read-only mode is enabled.
func (s *Session) ReadOnly() bool { return !s.CanControl() || s.readOnly.Load() }

// SetReadOnly toggles local read-only mode at runtime. Enabling control
// (ro == false) when CanControl is false returns errors.ErrUnsupported.
func (s *Session) SetReadOnly(ro bool) error {
	if !ro && !s.CanControl() {
		return errors.ErrUnsupported
	}
	s.readOnly.Store(ro)
	return nil
}

// Codec is the codec the picture comes in.
func (s *Session) Codec() string { return s.codec }

// RTT is the last measured round trip to the server, or zero before the
// first.
func (s *Session) RTT() time.Duration { return s.conn.RTT() }

// Done is closed when the session ends.
func (s *Session) Done() <-chan struct{} { return s.done }

// Err returns why the session ended, or nil while it lasts or once Close
// ended it.
func (s *Session) Err() error {
	select {
	case <-s.done:
		return s.err
	default:
		return nil
	}
}

// Close ends the session and waits for its worker. Never call it from the
// Presenter.
func (s *Session) Close() error {
	s.closing.Store(true)
	s.conn.Close("the client closed")
	<-s.done
	return nil
}

// Resize tells the server the view's size in physical pixels and its scale,
// once a resize settles. It does not send while ReadOnly is true, nor while
// the session keeps the display, by Config.KeepDisplay or SetKeepDisplay.
func (s *Session) Resize(width, height int, scale float64) error {
	return s.ResizeDisplay(DisplaySize{Width: width, Height: height, Scale: scale})
}

// ResizeDisplay is Resize for a size that is not the view's own.
func (s *Session) ResizeDisplay(size DisplaySize) error {
	if s.ReadOnly() {
		return errors.ErrUnsupported
	}
	s.displayMu.Lock()
	defer s.displayMu.Unlock()
	if s.keep {
		return errors.ErrUnsupported
	}
	s.followed, s.changed = true, true
	v := size.view()
	return s.conn.Send(&v)
}

// Key presses or releases a key by its USB HID usage on the keyboard page.
func (s *Session) Key(usage uint16, down bool) error {
	if s.ReadOnly() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.Key{Usage: usage, Down: down})
}

// Text sends typed text.
func (s *Session) Text(text string) error {
	if s.ReadOnly() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.Text{Text: text})
}

// Pointer moves the pointer to a position in the picture's pixels with
// buttons pressed.
func (s *Session) Pointer(x, y int, buttons Buttons) error {
	if s.ReadOnly() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.Pointer{X: int32(x), Y: int32(y), Buttons: wire.Buttons(buttons)})
}

// CanPointerDelta reports whether the server takes PointerDelta and the
// session is not read-only.
func (s *Session) CanPointerDelta() bool {
	return !s.ReadOnly() && s.caps&wire.CapPointerDelta != 0
}

// PointerDelta moves the pointer by dx and dy, right and down, as a mouse
// counting that many does, with buttons pressed after the move: what a game
// that hides the cursor and warps it back reads. Deltas waiting to be sent
// add up rather than replace each other. It returns errors.ErrUnsupported
// when the server does not take them or the session is read-only.
func (s *Session) PointerDelta(dx, dy int, buttons Buttons) error {
	if !s.CanPointerDelta() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.PointerDelta{DX: int32(dx), DY: int32(dy), Buttons: wire.Buttons(buttons)})
}

// Wheel scrolls by 120ths of a notch: a positive dy up, as a wheel turned
// away from the user, and a positive dx right.
func (s *Session) Wheel(dx, dy int) error {
	if s.ReadOnly() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.Wheel{DX: int32(dx), DY: int32(dy)})
}

// SendSAS asks the server to send the Secure Attention Sequence (Ctrl+Alt+Del).
func (s *Session) SendSAS() error {
	if s.ReadOnly() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.SAS{})
}

// Authenticate replies to the server's AuthRequest with credentials. Passing
// empty username and password cancels authentication.
func (s *Session) Authenticate(username, password string) error {
	if s.ReadOnly() {
		return errors.ErrUnsupported
	}
	return s.conn.Send(&wire.AuthResponse{Username: username, Password: password})
}

// receive decodes and presents what the server sends until the session ends.
func (s *Session) receive() {
	var dec Decoder
	var width, height uint32
	// needKey says the decoder lacks the references of the units coming, and
	// asked says a keyframe has been asked for since.
	needKey, asked := true, false
	var failure error // an error of this end, which ends the session
	defer func() {
		if dec != nil {
			dec.Close()
		}
		if s.audio != nil {
			s.audio.close()
		}
		s.stopTransfers()
		s.err = s.conn.Err()
		if failure != nil {
			s.err = failure
		} else if s.closing.Load() && s.err == wire.ErrClosed {
			s.err = nil
		}
		close(s.done)
	}()
	askKey := func() {
		needKey = true
		if !asked {
			asked = s.conn.Send(&wire.KeyframeRequest{}) == nil
		}
	}
	p := s.cfg.Presenter
	for {
		m, err := s.conn.Receive()
		if err != nil {
			return
		}
		switch m := m.(type) {
		case *wire.AccessUnit:
			s.stats.unit(len(m.Data))
			if dec == nil || m.Width != width || m.Height != height {
				if dec != nil {
					dec.Close()
					dec = nil
				}
				if dec, err = s.cfg.Decoders.New(s.codec, int(m.Width), int(m.Height)); err != nil {
					wire.ReleaseAccessUnit(m)
					failure = err
					s.conn.Close(err.Error())
					return
				}
				width, height, needKey = m.Width, m.Height, true
				if _, ok := dec.(nv12Decoder); !ok || p != nil {
					// View draws RGBA pictures from such a decoder.
					s.frames.refuseNV12()
				}
			}
			if needKey && !m.Key {
				wire.ReleaseAccessUnit(m)
				s.stats.drop()
				askKey()
				continue
			}
			picture, shown, err := s.decode(dec, m.Data)
			if err != nil {
				wire.ReleaseAccessUnit(m)
				s.stats.drop()
				if flusher, ok := dec.(interface{ Flush() }); ok {
					flusher.Flush()
				}
				askKey()
				continue
			}
			frameTime := m.Time
			wire.ReleaseAccessUnit(m)
			needKey, asked = false, false
			if shown {
				s.frames.pictureAt.Store(frameTime)
				// Measured once the picture is ready to draw, as TestLatency
				// measures it.
				clock, ok := s.conn.PeerClock()
				s.stats.picture(time.Duration(clock-frameTime), ok)
				if ok && s.audio != nil {
					s.audio.picture(time.Duration(clock - frameTime))
				}
				if p != nil && picture != nil {
					p.Picture(picture)
				}
			}
		case *wire.CursorShape:
			shape := CursorShape{
				Width: int(m.Width), Height: int(m.Height),
				HotX: int(m.HotX), HotY: int(m.HotY), Pixels: m.Pixels,
			}
			s.frames.pushCursorShape(shape)
			if p != nil {
				p.CursorShape(shape)
			}
		case *wire.CursorPosition:
			s.frames.pushCursorPosition(int(m.X), int(m.Y), m.Visible)
			if p != nil {
				p.CursorPosition(int(m.X), int(m.Y), m.Visible)
			}
		case *wire.Audio:
			if s.audio != nil {
				s.audio.packet(s.conn, m)
			}
			wire.ReleaseAudio(m)
		case *wire.DisplayList:
			s.displayList(m)
		case *wire.Limits:
			l := Limits(*m)
			s.limits.Store(&l)
			if s.cfg.OnLimits != nil {
				s.cfg.OnLimits(l)
			}
		case *wire.PrivacyScreenState:
			s.privacy(m)
		case *wire.AuthRequest:
			if s.cfg.OnAuth != nil {
				s.cfg.OnAuth(AuthRequest{NeedUsername: m.NeedUsername, Message: m.Message})
			}
		default:
			s.handleTransfer(m)
		}
	}
}

// decode decodes unit into the frame store: as NV12 planes while View draws
// them on the GPU, else as a picture, which it returns. shown reports
// whether unit gave one.
func (s *Session) decode(dec Decoder, unit []byte) (picture image.Image, shown bool, err error) {
	if nd, ok := dec.(nv12Decoder); ok && s.frames.wantsNV12() {
		planes, err := nd.DecodeNV12(unit)
		if err != nil || planes == nil {
			return nil, false, err
		}
		s.frames.pushNV12(planes)
		return nil, true, nil
	}
	if picture, err = dec.Decode(unit); err != nil || picture == nil {
		return nil, false, err
	}
	s.frames.pushPicture(picture)
	return picture, true, nil
}
