// Package host runs an NSGo Remote server on this system's platform backends,
// either listening on a TCP address (Start) or serving caller-provided byte
// streams directly (Serve). It enforces one session at a time, supports
// graceful handoff between reconnecting clients, and journals and restores
// display modes across sessions and restarts.
package host

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/internal/wire"
	"github.com/oneo-me/nsgo-remote/server"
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

	initMu   sync.Mutex
	srv      *server.Server
	journal  *display.Journal
	restored bool

	mu       sync.Mutex
	listener net.Listener
	session  *session
	starting bool
	stoppers int
	stopCh   chan struct{}
	active   int
	drained  chan struct{}
}

const (
	// endingGrace is how long a client waits for the session before it to
	// start ending, as its client may just have left it to reconnect.
	endingGrace = time.Second
	// endingWait is how long a client then waits for that session to
	// restore the display.
	endingWait = 10 * time.Second
)

// session is the running session: its client's address, how to end it,
// whether it is ending and whether it has ended.
type session struct {
	from   string
	end    context.CancelFunc
	once   sync.Once
	ending chan struct{} // closed once the client or the host ends it
	done   chan struct{} // closed once the display is restored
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

// State is whether the host listens, where, and the address of the client
// it serves.
type State struct {
	Listening bool
	Address   string
	Session   string
}

// State returns the host's state.
func (h *Host) State() State {
	h.mu.Lock()
	defer h.mu.Unlock()
	var s State
	if h.session != nil {
		s.Session = h.session.from
	}
	if h.listener != nil {
		s.Listening, s.Address = true, h.listener.Addr().String()
	}
	return s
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
// restores any leftover journal before the first session runs.
func (h *Host) ensureInit() (*server.Server, error) {
	h.initMu.Lock()
	defer h.initMu.Unlock()
	if h.srv == nil {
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
		if h.SendSAS != nil {
			cfg.SendSAS = h.SendSAS
		}
		h.configureFiles(&cfg)
		h.srv = server.New(cfg)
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
		busy := h.session != nil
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

// serveSession runs a session on stream. It refuses stream while another
// session runs, unless that one ends within endingGrace and restores the
// display within endingWait.
func (h *Host) serveSession(ctx context.Context, srv *server.Server, stream io.ReadWriteCloser, remoteAddr string, l net.Listener, stopCh <-chan struct{}) error {
	h.mu.Lock()
	for h.session != nil && h.stoppers == 0 && (l == nil || h.listener == l) {
		cur := h.session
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
	sctx, end := context.WithCancel(ctx)
	s := &session{from: remoteAddr, ending: make(chan struct{}), done: make(chan struct{})}
	s.end = func() { s.ended(); end() }
	h.session = s
	h.mu.Unlock()

	stopCancel := context.AfterFunc(ctx, s.ended)
	defer stopCancel()

	h.changed()
	if h.journal != nil {
		h.journal.SetNoVirtual(h.NoVirtualDisplay)
	}
	err := srv.Serve(sctx, sessionStream{stream, s})
	s.end()
	h.mu.Lock()
	h.session = nil
	h.mu.Unlock()
	close(s.done)
	if err != nil && !errors.Is(err, context.Canceled) && h.OnError != nil {
		h.OnError(err)
	}
	h.changed()
	return err
}

// EndSession ends the running session, which restores the display.
func (h *Host) EndSession() {
	h.mu.Lock()
	s := h.session
	h.mu.Unlock()
	if s != nil {
		s.end()
	}
}

// Stop stops listening and ends the session, returning once every active
// Serve call has finished and its display is restored.
func (h *Host) Stop() {
	h.mu.Lock()
	l, s := h.listener, h.session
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
	if s != nil {
		s.end()
	}
	if wait != nil {
		<-wait
	}

	h.mu.Lock()
	h.stoppers--
	h.mu.Unlock()
}

func (h *Host) changed() {
	if h.OnChange != nil {
		h.OnChange()
	}
}
