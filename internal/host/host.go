// Package host runs the server inside the app: it listens where the app's
// settings say, on this system's backends, serves one client at a time and
// restores a journal left behind before listening.
package host

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/oneo-me/nsgo-remote/internal/display"
	"github.com/oneo-me/nsgo-remote/internal/wire"
	"github.com/oneo-me/nsgo-remote/server"
)

// DefaultAddress is where the server listens unless the user changes it.
const DefaultAddress = "127.0.0.1:47100"

// Host is the app's server, stopped until Start.
type Host struct {
	// Platform, when set, replaces this system's capture, encoders,
	// injection and cursor, and the display modes the journal follows views
	// through.
	Platform func() (server.Config, display.Backend, error)
	// OnChange, when set, hears every change of State from the host's
	// goroutines.
	OnChange func()
	// OnError, when set, hears a session that ended with an error.
	OnError func(err error)

	mu       sync.Mutex
	srv      *server.Server
	journal  *display.Journal
	listener net.Listener
	session  *session
	serving  sync.WaitGroup
	starting bool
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

// sessionConn tells its session that it is ending once reading it fails or
// the session closes it.
type sessionConn struct {
	net.Conn
	s *session
}

func (c sessionConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		c.s.ended()
	}
	return n, err
}

func (c sessionConn) Close() error {
	c.s.ended()
	return c.Conn.Close()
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

// Start restores a journal left behind, then listens on address, a host
// and port; it does nothing while the host listens. The backends are made
// on the first start that succeeds and kept for the next.
func (h *Host) Start(address string) error {
	h.mu.Lock()
	if h.listener != nil || h.starting {
		h.mu.Unlock()
		return nil
	}
	h.starting = true
	h.mu.Unlock()
	l, err := h.start(address)
	h.mu.Lock()
	h.starting, h.listener = false, l
	h.mu.Unlock()
	if err != nil {
		return err
	}
	h.changed()
	h.serving.Go(func() { h.accept(l) })
	return nil
}

func (h *Host) start(address string) (net.Listener, error) {
	if h.srv == nil {
		p := h.Platform
		if p == nil {
			p = platform
		}
		cfg, modes, err := p()
		if err != nil {
			return nil, err
		}
		path, err := display.Path()
		if err != nil {
			return nil, err
		}
		h.journal = display.NewJournal(path, modes)
		cfg.Display = h.journal
		h.srv = server.New(cfg)
	}
	if err := h.journal.Restore(); err != nil {
		return nil, err
	}
	return net.Listen("tcp", address)
}

// accept serves l's connections until it closes.
func (h *Host) accept(l net.Listener) {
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
		h.serving.Go(func() { h.serve(l, c) })
	}
}

// serve runs a session on c, which l accepted. It refuses c while another
// session runs, unless that one ends within endingGrace and restores the
// display within endingWait.
func (h *Host) serve(l net.Listener, c net.Conn) {
	h.mu.Lock()
	for h.session != nil && h.listener == l {
		cur := h.session
		h.mu.Unlock()
		select {
		case <-cur.ending:
		case <-time.After(endingGrace):
			wire.Refuse(c, server.ErrBusy.Error())
			return
		}
		select {
		case <-cur.done:
		case <-time.After(endingWait):
			wire.Refuse(c, server.ErrBusy.Error())
			return
		}
		h.mu.Lock()
	}
	if h.listener != l {
		h.mu.Unlock()
		c.Close()
		return
	}
	ctx, end := context.WithCancel(context.Background())
	s := &session{from: c.RemoteAddr().String(), ending: make(chan struct{}), done: make(chan struct{})}
	s.end = func() { s.ended(); end() }
	h.session = s
	h.mu.Unlock()
	h.changed()
	err := h.srv.Serve(ctx, sessionConn{c, s})
	s.end()
	h.mu.Lock()
	h.session = nil
	h.mu.Unlock()
	close(s.done)
	if err != nil && !errors.Is(err, context.Canceled) && h.OnError != nil {
		h.OnError(err)
	}
	h.changed()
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

// Stop stops listening and ends the session, returning once its display is
// restored.
func (h *Host) Stop() {
	h.mu.Lock()
	l, s := h.listener, h.session
	h.listener = nil
	h.mu.Unlock()
	if l != nil {
		l.Close()
	}
	if s != nil {
		s.end()
	}
	h.serving.Wait()
}

func (h *Host) changed() {
	if h.OnChange != nil {
		h.OnChange()
	}
}
