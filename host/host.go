// Package host runs an NSGo Remote server on this system's platform backends,
// either listening on a TCP address (Start) or serving caller-provided byte
// streams directly (Serve). It runs one session at a time unless MaxSessions
// allows more, supports graceful handoff between reconnecting clients, and
// journals and restores display modes across sessions and restarts.
package host

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/cover"
	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// DefaultAddress is where the server listens unless the user changes it.
const DefaultAddress = "127.0.0.1:47100"

// Host manages the platform backends, display journal and active session of a
// server. A zero Host is ready to use with Start or Serve.
type Host struct {
	// Platform, when set, replaces this system's capture, encoders,
	// injection and cursor, and the display modes the journal follows views
	// through.
	Platform func() (server.Config, DisplayBackend, error)
	// OnChange, when set, hears every change of State from the host's
	// goroutines.
	OnChange func()
	// OnError, when set, hears a session that ended with an error.
	OnError func(err error)
	// OnDisplayError, when set, hears why the display could not follow the
	// controlling client's view while its session goes on, once until the
	// reason changes, and nil once the display follows again or the session
	// ends. It must not block or select a display.
	OnDisplayError func(err error)
	// OnTextError, when set, hears that some of a text a client typed was
	// left out, and why, without the text. It must not block.
	OnTextError func(err error)
	// SendSAS, when set, handles a client's Secure Attention Sequence
	// (Ctrl+Alt+Del) request instead of the platform injector.
	SendSAS func()
	// NoClipboard leaves the session's clipboard and the client's apart.
	NoClipboard bool
	// NoFiles refuses files the client sends.
	NoFiles bool
	// DropDir, when set, returns the folder files the client sends go
	// into, instead of the desktop of the user running the host.
	DropDir func() (string, error)
	// TempDir, when set, returns the folder under which each session keeps
	// the files copied on the client's clipboard while it lasts, instead of
	// the system's temporary folder.
	TempDir func() (string, error)
	// AdjustFile, when set, is called on each file the client sends once it
	// is written and each folder once it is made, such as to give it the
	// signed-in user as its owner when the host runs as another; an error
	// fails the transfer, which removes what it wrote.
	AdjustFile func(path string, dir bool) error
	// OnTransfer, when set, hears the progress of each file transfer from
	// the session's goroutines. It must not block.
	OnTransfer func(server.Transfer)
	// NoAudio keeps the system's sound from clients, which then get none.
	NoAudio bool
	// NoVirtualDisplay keeps the display shown on its own modes, the
	// closest to the client's view, instead of adding a virtual display of
	// the view's size where none fits, as macOS and Hyprland can. Sessions
	// read it as they start.
	NoVirtualDisplay bool
	// KeepDisplay leaves the displays in the modes they have instead of
	// following the controlling client's view, which then scales the
	// picture. A change takes effect once no session runs.
	KeepDisplay bool
	// PrivacyText is what the privacy screen a client may put up says on this
	// computer's displays, for whoever is at it. Empty fields use English.
	PrivacyText PrivacyText
	// OnPrivacyStuck, when set, is called when a privacy screen is still over
	// the displays seconds after it was lifted or hidden, as where the app's
	// main thread no longer answers. Only the end of the process shows them
	// then, which is what a program under RunMain does without it.
	OnPrivacyStuck func()
	// ReadOnly enforces read-only mode on all sessions served by this host.
	ReadOnly bool
	// MaxSessions bounds how many sessions may run concurrently: 0 defaults
	// to 1, positive values allow up to MaxSessions concurrent sessions, and
	// negative values allow unlimited concurrent sessions.
	MaxSessions int

	initMu      sync.Mutex
	baseReady   bool
	baseCfg     server.Config
	srvSettings hostSettings
	srv         *server.Server
	journal     *display.Journal
	restored    bool

	mu       sync.Mutex
	listener net.Listener
	all      []*session
	nextID   uint64
	starting bool
	stoppers int
	stopCh   chan struct{}
	active   int
	drained  chan struct{}
}

// PrivacyText is the text of the privacy screen: Line says why the display is
// dark, and Hint that holding Esc brings it back.
type PrivacyText struct{ Line, Hint string }

type hostSettings struct {
	readOnly    bool
	maxSessions int
	noClipboard bool
	noFiles     bool
	noAudio     bool
	keepDisplay bool
}

const (
	// endingGrace is how long a client waits for the session before it to
	// start ending, as its client may just have left it to reconnect.
	endingGrace = time.Second
	// endingWait is how long a client then waits for that session to
	// restore the display.
	endingWait = 10 * time.Second
)

// session is one running or handshaking session on the host.
type session struct {
	id       string
	from     string
	readOnly bool
	admitted bool
	end      context.CancelFunc
	once     sync.Once
	ending   chan struct{} // closed once the client or the host ends it
	done     chan struct{} // closed once the session finishes and restores
}

func (s *session) ended() { s.once.Do(func() { close(s.ending) }) }

// sessionStream tells its session that it is ending once reading it fails or
// the session closes it.
type sessionStream struct {
	io.ReadWriteCloser
	s *session
}

func (c sessionStream) Read(p []byte) (int, error) {
	n, err := c.ReadWriteCloser.Read(p)
	if err != nil {
		c.s.ended()
	}
	return n, err
}

func (c sessionStream) Close() error {
	c.s.ended()
	return c.ReadWriteCloser.Close()
}

// SessionInfo describes one active session on a Host.
type SessionInfo struct {
	ID       string
	Address  string
	ReadOnly bool
}

// State is whether the host listens, where, the first active client address,
// and how many sessions are active. State is comparable; call Sessions for the
// full per-session list.
type State struct {
	Listening    bool
	Address      string
	Session      string
	SessionCount int
}

// State returns the host's state.
func (h *Host) State() State {
	h.mu.Lock()
	defer h.mu.Unlock()
	var s State
	for _, sess := range h.all {
		if !sess.admitted {
			continue
		}
		if s.Session == "" {
			s.Session = sess.from
		}
		s.SessionCount++
	}
	if h.listener != nil {
		s.Listening, s.Address = true, h.listener.Addr().String()
	}
	return s
}

// Sessions returns a snapshot of the host's currently active sessions.
func (h *Host) Sessions() []SessionInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []SessionInfo
	for _, sess := range h.all {
		if !sess.admitted {
			continue
		}
		out = append(out, SessionInfo{
			ID:       sess.id,
			Address:  sess.from,
			ReadOnly: sess.readOnly,
		})
	}
	return out
}

func (h *Host) maxSessions() int {
	if h.MaxSessions == 0 {
		return 1
	}
	return h.MaxSessions
}

func (h *Host) settings() hostSettings {
	return hostSettings{
		readOnly:    h.ReadOnly,
		maxSessions: h.MaxSessions,
		noClipboard: h.NoClipboard,
		noFiles:     h.NoFiles,
		noAudio:     h.NoAudio,
		keepDisplay: h.KeepDisplay,
	}
}

func (h *Host) enter() (<-chan struct{}, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stoppers > 0 {
		return nil, false
	}
	h.active++
	if h.stopCh == nil {
		h.stopCh = make(chan struct{})
	}
	return h.stopCh, true
}

func (h *Host) leave() {
	h.mu.Lock()
	h.active--
	if h.active == 0 && h.drained != nil {
		close(h.drained)
		h.drained = nil
	}
	h.mu.Unlock()
}

// ensureInit lazily creates the platform backends and display journal and
// restores any leftover journal before the first session runs. When no
// sessions are active and host settings changed (for example after Stop and
// Start), it rebuilds the server wrapper without reinitializing the platform
// backends.
func (h *Host) ensureInit() (*server.Server, error) {
	h.initMu.Lock()
	defer h.initMu.Unlock()
	if !h.baseReady {
		p := h.Platform
		if p == nil {
			p = platform
		}
		cfg, modes, err := p()
		if err != nil {
			return nil, err
		}
		if modes != nil {
			path, err := display.Path()
			if err != nil {
				return nil, err
			}
			j := display.NewJournal(path, displayToInternal{modes})
			if fi, ok := modes.(displayFromInternal); ok {
				j.Virtual, _ = fi.b.(display.Virtuals)
			}
			if sd, ok := cfg.Displays.(shownDisplays); ok {
				j.OnVirtual = sd.sel.StandIn
			}
			h.journal = j
			cfg.Display = j
		} else if cfg.Display == nil {
			cfg.Display = noopDisplay{}
		}
		h.baseCfg = cfg
		h.baseReady = true
	}
	cur := h.settings()
	h.mu.Lock()
	idle := len(h.all) == 0
	h.mu.Unlock()
	if h.srv == nil || (idle && cur != h.srvSettings) {
		cfg := h.baseCfg
		if h.SendSAS != nil {
			cfg.SendSAS = h.SendSAS
		}
		if h.OnDisplayError != nil {
			cfg.OnDisplayError = h.OnDisplayError
		}
		if h.OnTextError != nil {
			cfg.OnTextError = h.OnTextError
		}
		if cur.keepDisplay {
			cfg.Display = noopDisplay{}
		}
		if c, ok := cfg.PrivacyScreen.(*cover.Cover); ok {
			c.SetText(cover.Text(h.PrivacyText))
			if h.OnPrivacyStuck != nil {
				c.OnStuck(h.OnPrivacyStuck)
			}
		}
		h.configureFiles(&cfg)
		cfg.ReadOnly = cur.readOnly
		cfg.MaxSessions = cur.maxSessions
		h.srv = server.New(cfg)
		h.srvSettings = cur
	}
	if !h.restored {
		if h.journal != nil {
			if err := h.journal.Restore(); err != nil {
				return nil, err
			}
		}
		h.restored = true
	}
	return h.srv, nil
}

// Start restores a journal left behind, then listens on address, a host
// and port; it does nothing while the host listens. The backends are made
// on the first start or Serve that succeeds and kept for the next.
func (h *Host) Start(address string) error {
	h.mu.Lock()
	if h.listener != nil || h.starting {
		h.mu.Unlock()
		return nil
	}
	if h.stoppers > 0 {
		h.mu.Unlock()
		return context.Canceled
	}
	h.starting = true
	h.active++
	if h.stopCh == nil {
		h.stopCh = make(chan struct{})
	}
	stopCh := h.stopCh
	h.mu.Unlock()

	l, srv, err := h.start(address)

	h.mu.Lock()
	h.starting = false
	if err != nil || h.stoppers > 0 {
		h.mu.Unlock()
		if l != nil {
			l.Close()
		}
		h.leave()
		if err != nil {
			return err
		}
		return context.Canceled
	}
	h.listener = l
	h.mu.Unlock()
	h.changed()
	go func() {
		defer h.leave()
		h.accept(l, srv, stopCh)
	}()
	return nil
}

func (h *Host) start(address string) (net.Listener, *server.Server, error) {
	srv, err := h.ensureInit()
	if err != nil {
		return nil, nil, err
	}
	if h.journal != nil {
		h.mu.Lock()
		busy := len(h.all) > 0
		h.mu.Unlock()
		if !busy {
			if err := h.journal.Restore(); err != nil {
				return nil, nil, err
			}
		}
	}
	l, err := net.Listen("tcp", address)
	if err != nil {
		return nil, nil, err
	}
	return l, srv, nil
}

// Serve runs a single session on stream until either end closes it, the
// stream breaks, the client misses its heartbeats, ctx is done, or EndSession
// or Stop is called, then restores the display. On the first call it lazily
// initializes the platform backends and restores any leftover display journal;
// if initialization fails, it refuses stream with the error message before
// returning the error so the client receives a descriptive ClosedError.
func (h *Host) Serve(ctx context.Context, stream io.ReadWriteCloser, remoteAddr string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if remoteAddr == "" {
		if ra, ok := stream.(interface{ RemoteAddr() net.Addr }); ok && ra.RemoteAddr() != nil {
			remoteAddr = ra.RemoteAddr().String()
		}
	}
	stopCh, ok := h.enter()
	if !ok {
		wire.Refuse(stream, "the server stopped")
		return context.Canceled
	}
	defer h.leave()

	srv, err := h.ensureInit()
	if err != nil {
		wire.Refuse(stream, err.Error())
		return err
	}
	return h.serveSession(ctx, srv, stream, remoteAddr, nil, stopCh)
}

// accept serves l's connections until it closes.
func (h *Host) accept(l net.Listener, srv *server.Server, stopCh <-chan struct{}) {
	for {
		c, err := l.Accept()
		if err != nil {
			h.mu.Lock()
			if h.listener == l {
				h.listener = nil
			}
			h.mu.Unlock()
			l.Close()
			h.changed()
			return
		}
		if tc, ok := c.(*net.TCPConn); ok {
			tc.SetNoDelay(true)
		}
		h.mu.Lock()
		if h.listener != l || h.stoppers > 0 {
			h.mu.Unlock()
			c.Close()
			continue
		}
		h.active++
		h.mu.Unlock()
		go func() {
			defer h.leave()
			_ = h.serveSession(context.Background(), srv, c, c.RemoteAddr().String(), l, stopCh)
		}()
	}
}

// serveSession runs a session on stream. When MaxSessions is 0 or 1, it
// preserves the single-session graceful handoff (waiting up to endingGrace for
// an ending session and endingWait for display restore). When concurrent
// sessions are allowed and capacity remains, it admits connections immediately.
func (h *Host) serveSession(ctx context.Context, srv *server.Server, stream io.ReadWriteCloser, remoteAddr string, l net.Listener, stopCh <-chan struct{}) error {
	limit := h.maxSessions()
	h.mu.Lock()
	if limit == 1 {
		for len(h.all) >= 1 && h.stoppers == 0 && (l == nil || h.listener == l) {
			cur := h.all[0]
			h.mu.Unlock()

			grace := time.NewTimer(endingGrace)
			select {
			case <-cur.ending:
				grace.Stop()
			case <-ctx.Done():
				grace.Stop()
				stream.Close()
				return ctx.Err()
			case <-stopCh:
				grace.Stop()
				stream.Close()
				return context.Canceled
			case <-grace.C:
				wire.Refuse(stream, server.ErrBusy.Error())
				return server.ErrBusy
			}

			wait := time.NewTimer(endingWait)
			select {
			case <-cur.done:
				wait.Stop()
			case <-ctx.Done():
				wait.Stop()
				stream.Close()
				return ctx.Err()
			case <-stopCh:
				wait.Stop()
				stream.Close()
				return context.Canceled
			case <-wait.C:
				wire.Refuse(stream, server.ErrBusy.Error())
				return server.ErrBusy
			}

			h.mu.Lock()
		}
	} else if limit > 0 && len(h.all) >= limit {
		h.mu.Unlock()
		wire.Refuse(stream, server.ErrBusy.Error())
		return server.ErrBusy
	}
	if h.stoppers > 0 || (l != nil && h.listener != l) {
		h.mu.Unlock()
		stream.Close()
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		h.mu.Unlock()
		stream.Close()
		return err
	}
	h.nextID++
	sctx, end := context.WithCancel(ctx)
	ro := h.ReadOnly
	s := &session{
		id:       strconv.FormatUint(h.nextID, 10),
		from:     remoteAddr,
		readOnly: ro,
		ending:   make(chan struct{}),
		done:     make(chan struct{}),
	}
	s.end = func() { s.ended(); end() }
	h.all = append(h.all, s)
	h.mu.Unlock()

	stopCancel := context.AfterFunc(ctx, s.ended)
	defer stopCancel()

	if h.journal != nil {
		h.journal.SetNoVirtual(h.NoVirtualDisplay)
	}
	if c, ok := h.baseCfg.Capturer.(interface{ SetInputUnused(bool) }); ok {
		c.SetInputUnused(ro)
	}
	err := srv.ServeWith(sctx, sessionStream{stream, s}, server.SessionOptions{
		ReadOnly: ro,
		OnStart: func(effectiveRO bool) {
			h.mu.Lock()
			s.admitted = true
			s.readOnly = effectiveRO
			h.mu.Unlock()
			h.changed()
		},
	})
	s.end()
	h.mu.Lock()
	wasAdmitted := s.admitted
	if i := slices.Index(h.all, s); i >= 0 {
		h.all = slices.Delete(h.all, i, i+1)
	}
	h.mu.Unlock()
	close(s.done)
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, server.ErrBusy) && h.OnError != nil {
		h.OnError(err)
	}
	if wasAdmitted {
		h.changed()
	}
	return err
}

// EndSession ends all active sessions, restoring the display if a controlling
// session was running.
func (h *Host) EndSession() {
	h.mu.Lock()
	all := slices.Clone(h.all)
	h.mu.Unlock()
	for _, s := range all {
		s.end()
	}
}

// EndSessionByID ends the active session with the given ID, if any.
func (h *Host) EndSessionByID(id string) {
	h.mu.Lock()
	var target *session
	for _, s := range h.all {
		if s.id == id {
			target = s
			break
		}
	}
	h.mu.Unlock()
	if target != nil {
		target.end()
	}
}

// Displays returns the host's displays, or errors.ErrUnsupported when the
// platform has no Displays backend.
func (h *Host) Displays() ([]server.DisplayInfo, error) {
	srv, err := h.ensureInit()
	if err != nil {
		return nil, err
	}
	return srv.Displays()
}

// SelectDisplay switches the display shown by the host (an ID from Displays,
// "" for the primary display, or server.AllDisplays), broadcasting the updated
// list and forcing a keyframe for all active sessions.
func (h *Host) SelectDisplay(id string) error {
	srv, err := h.ensureInit()
	if err != nil {
		return err
	}
	return srv.SelectDisplay(id)
}

// settleWait bounds how long Stop waits for the desktop to let go of a
// session's capture and input. Giving an input method back takes a few tenths
// of a second, and a portal that hangs never does; a variable for tests.
var settleWait = 5 * time.Second

// Stop stops listening and ends all active sessions, returning once every
// active Serve call has finished, any modified display is restored and the
// desktop has back what its portal lent, as the user's input method, so that
// the process may exit. A portal that hangs holds it up for a few seconds,
// which OnError then hears.
func (h *Host) Stop() {
	h.mu.Lock()
	l := h.listener
	all := slices.Clone(h.all)
	h.listener = nil
	h.stoppers++
	if h.stopCh != nil {
		close(h.stopCh)
		h.stopCh = nil
	}
	var wait chan struct{}
	if h.active > 0 {
		if h.drained == nil {
			h.drained = make(chan struct{})
		}
		wait = h.drained
	}
	h.mu.Unlock()

	if l != nil {
		l.Close()
	}
	for _, s := range all {
		s.end()
	}
	if wait != nil {
		<-wait
	}
	h.settle()

	h.mu.Lock()
	h.stoppers--
	h.mu.Unlock()
}

func (h *Host) settle() {
	h.initMu.Lock()
	c, ok := h.baseCfg.Capturer.(interface{ Settle(context.Context) error })
	h.initMu.Unlock()
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), settleWait)
	defer cancel()
	if err := c.Settle(ctx); err != nil && h.OnError != nil {
		h.OnError(err)
	}
}

func (h *Host) changed() {
	if h.OnChange != nil {
		h.OnChange()
	}
}
