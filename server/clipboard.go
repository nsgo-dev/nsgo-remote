package server

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/transfer"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// MaxClipboardFiles caps the files of one clipboard copy, which go to the
// other end as soon as they are copied; a larger copy sends none of them.
const MaxClipboardFiles = transfer.MaxClipboard

var (
	// ErrNoSession reports that no session is running.
	ErrNoSession = errors.New("server: no session is running")
	// ErrNoFileReceive reports a client that takes no files from the
	// server.
	ErrNoFileReceive = errors.New("server: the client takes no files")
	// ErrCanceled reports a transfer canceled on either end or by the
	// session ending.
	ErrCanceled = transfer.ErrCanceled
)

// ErrClipboardUnavailable reports a clipboard that cannot be reached now,
// such as on a locked screen; the session tries again on its next change.
var ErrClipboardUnavailable = errors.New("server: the clipboard is unavailable")

// ClipboardContent is what a clipboard holds that the session carries:
// text, a PNG image, or local files and folders, which go in place of the
// others.
type ClipboardContent struct {
	Text  string
	PNG   []byte
	Files []string
}

// Clipboard reads and writes the server session's clipboard. The session
// calls it from one goroutine at a time.
type Clipboard interface {
	// ChangeCount returns a number that changes whenever the clipboard
	// does, or ok false while the clipboard cannot be reached.
	ChangeCount() (count int64, ok bool)
	Read() (ClipboardContent, error)
	// Write replaces the clipboard with c.
	Write(c ClipboardContent) error
}

// Files says where a session puts the files its client sends.
type Files struct {
	// DropDir returns the folder files dropped on the client's view go
	// into, beside what is there under names like "name (2).ext"; nil
	// refuses dropped files.
	DropDir func() (string, error)
	// TempDir returns the folder under which each session keeps the files
	// copied to the client's clipboard while it lasts; nil uses
	// os.TempDir.
	TempDir func() (string, error)
	// Adjust, when set, is called on each received file once it is written
	// and each folder once it is made, such as to give it the signed-in
	// user as its owner; an error fails the transfer.
	Adjust func(path string, dir bool) error
}

// Transfer is where a file transfer is: files a user sends either way,
// dropped on or picked in the client or sent with Server.SendFiles, or the
// files of a clipboard copy either way. Done says it ended, with Err nil
// once every file was kept.
type Transfer struct {
	ID        uint32
	Clipboard bool
	// Incoming says the files come from the other end.
	Incoming     bool
	Name         string // the entry being sent, slash-separated
	Bytes, Total int64
	Done         bool
	Err          error
}

func transferOf(p transfer.Progress) Transfer {
	return Transfer{
		ID: p.ID, Clipboard: p.Kind == wire.FileClipboard, Incoming: p.Incoming,
		Name: p.Name, Bytes: p.Bytes, Total: p.Total, Done: p.Done, Err: p.Err,
	}
}

// clipboardPoll is how often the session checks the clipboard's change
// count.
var clipboardPoll = 250 * time.Millisecond

// caps returns the features cfg offers the client for a session with readOnly.
func (cfg *Config) caps(readOnly bool) wire.Capabilities {
	var caps wire.Capabilities
	if cfg.Clipboard != nil {
		caps |= wire.CapClipboard
		if readOnly {
			caps |= wire.CapClipboardSendOnly
		}
	}
	if !readOnly && cfg.Files != nil && cfg.Files.DropDir != nil {
		caps |= wire.CapFiles
	}
	return caps
}

type clipboardSub struct {
	follow  bool
	initial bool
}

type clipboardApply struct {
	from    *session
	content transfer.Content
}

// clipboardHub serializes all calls to server.Clipboard on a single goroutine
// across concurrent sessions, polling local changes once and fanning them out
// to every attached session that takes server clipboard updates.
type clipboardHub struct {
	cb Clipboard

	mu      sync.Mutex
	subs    map[*session]*clipboardSub
	hasLast bool
	last    transfer.Content
	applyCh chan clipboardApply
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func newClipboardHub(cb Clipboard) *clipboardHub {
	return &clipboardHub{
		cb:      cb,
		subs:    map[*session]*clipboardSub{},
		applyCh: make(chan clipboardApply, 1),
	}
}

func (h *clipboardHub) attach(s *session, follow bool) {
	h.mu.Lock()
	for !h.running && h.done != nil {
		done := h.done
		h.mu.Unlock()
		<-done
		h.mu.Lock()
	}
	sub := &clipboardSub{follow: follow, initial: true}
	h.subs[s] = sub
	if h.running {
		if follow && h.hasLast && !h.last.Empty() {
			s.clip.Changed(h.last, true)
			sub.initial = false
		}
	} else {
		h.hasLast = false
		h.last = transfer.Content{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		h.running = true
		h.cancel = cancel
		h.done = done
		go h.run(ctx, done)
	}
	h.mu.Unlock()
}

func (h *clipboardHub) detach(s *session) {
	h.mu.Lock()
	delete(h.subs, s)
	empty := len(h.subs) == 0
	var cancel context.CancelFunc
	var done chan struct{}
	if empty && h.running {
		cancel, done = h.cancel, h.done
		h.running = false
		h.cancel = nil
	}
	h.mu.Unlock()

	if cancel != nil {
		cancel()
		<-done
	}
}

func (h *clipboardHub) apply(from *session, c transfer.Content) {
	if from.readOnly {
		return
	}
	for {
		select {
		case h.applyCh <- clipboardApply{from: from, content: c}:
			return
		default:
			select {
			case <-h.applyCh:
			default:
			}
		}
	}
}

func (h *clipboardHub) run(ctx context.Context, done chan struct{}) {
	defer func() {
		h.mu.Lock()
		if h.done == done {
			h.running = false
			h.cancel = nil
			h.done = nil
		}
		h.mu.Unlock()
		close(done)
	}()

	ticker := time.NewTicker(clipboardPoll)
	defer ticker.Stop()

	lastCount, known := int64(0), false
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-h.applyCh:
			if h.cb.Write(ClipboardContent(req.content)) == nil {
				lastCount, known = h.cb.ChangeCount()
				h.mu.Lock()
				h.last, h.hasLast = req.content, true
				for s, sub := range h.subs {
					sub.initial = false
					if s != req.from && sub.follow && s.clip != nil {
						s.clip.Changed(req.content, false)
					}
				}
				h.mu.Unlock()
			}
		case <-ticker.C:
			h.mu.Lock()
			anyFollow := false
			for _, sub := range h.subs {
				if sub.follow {
					anyFollow = true
					break
				}
			}
			h.mu.Unlock()
			if !anyFollow {
				continue
			}
			n, ok := h.cb.ChangeCount()
			if !ok || (known && n == lastCount) {
				continue
			}
			c, err := h.cb.Read()
			if err != nil {
				continue
			}
			lastCount, known = n, true
			content := transfer.Content(c)
			h.mu.Lock()
			h.last, h.hasLast = content, true
			for s, sub := range h.subs {
				if sub.follow && s.clip != nil {
					s.clip.Changed(content, sub.initial)
					sub.initial = false
				}
			}
			h.mu.Unlock()
		}
	}
}

// startTransfers starts the session's transfers and clipboard for the
// features both ends take.
func (s *session) startTransfers(peer wire.Capabilities) {
	both := s.cfg.caps(s.readOnly) & peer
	if both == 0 && !peer.Has(wire.CapServerFiles) {
		return
	}
	var opts transfer.Options
	if f := s.cfg.Files; f != nil {
		opts.TempDir, opts.Adjust = f.TempDir, f.Adjust
		if !s.readOnly && both.Has(wire.CapFiles) {
			opts.DropDir = f.DropDir
		}
	}
	if s.cfg.OnTransfer != nil {
		opts.OnProgress = func(p transfer.Progress) { s.cfg.OnTransfer(transferOf(p)) }
	}
	// The client numbers its transfers from 1.
	m := transfer.New(s.conn, opts, 2)
	s.srv.mu.Lock()
	s.files = m
	s.srv.mu.Unlock()
	if !both.Has(wire.CapClipboard) || s.srv.clip == nil {
		return
	}
	// A client keeping its clipboard one way takes none of this end's.
	noSend := s.peer.Has(wire.CapClipboardSendOnly)
	// A read-only session never writes to the server's clipboard.
	noReceive := s.readOnly
	s.clip = transfer.NewClipboardSync(m, transfer.ClipboardOptions{
		NoSend:    noSend,
		NoReceive: noReceive,
		Apply: func(c transfer.Content) {
			s.srv.clip.apply(s, c)
		},
	})
	s.clipAttached = true
	s.srv.clip.attach(s, !noSend)
}

// CanSendFiles reports whether a session runs whose client takes files
// sent with SendFiles.
func (s *Server) CanSendFiles() bool {
	return s.fileSession() != nil
}

// fileSession returns the controlling session if it accepts server files, or
// the first active session that does.
func (s *Server) fileSession() *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.controller != nil && s.controller.files != nil && s.controller.peer.Has(wire.CapServerFiles) {
		return s.controller
	}
	for _, ss := range s.sessions {
		if ss.files != nil && ss.peer.Has(wire.CapServerFiles) {
			return ss
		}
	}
	return nil
}

// SendFiles sends the local files and folders at paths, folders with
// everything below them, to an active session's client (preferring the
// controlling session), which puts them in its folder of received files, its
// user's downloads unless it says otherwise, beside what is there. It returns
// the transfer's ID at once; Config.OnTransfer hears its progress and how it
// ends, and CancelTransfer stops it. Ending the session cancels it, and the
// client removes what it wrote.
func (s *Server) SendFiles(paths []string) (uint32, error) {
	s.mu.Lock()
	hasAny := len(s.sessions) > 0
	s.mu.Unlock()
	if !hasAny {
		return 0, ErrNoSession
	}
	ss := s.fileSession()
	if ss == nil {
		return 0, ErrNoFileReceive
	}
	if len(paths) == 0 {
		return 0, errors.New("server: no files to send")
	}
	return ss.files.Send(context.Background(), wire.FileDrop, paths, nil), nil
}

// CancelTransfer stops transfer id on any active session either way, and
// the end receiving it removes what it wrote.
func (s *Server) CancelTransfer(id uint32) {
	s.mu.Lock()
	var targets []*transfer.Manager
	for _, ss := range s.sessions {
		if ss.files != nil {
			targets = append(targets, ss.files)
		}
	}
	s.mu.Unlock()
	for _, m := range targets {
		m.Cancel(id)
	}
}

// handleTransfer takes a clipboard or file message from the client.
func (s *session) handleTransfer(m wire.Message) {
	if s.files != nil && s.files.Handle(m) {
		return
	}
	if s.clip != nil {
		s.clip.Handle(m)
	}
}

// stopTransfers ends the session's transfers once it stopped receiving.
func (s *session) stopTransfers() {
	if s.clipAttached {
		s.srv.clip.detach(s)
		s.clipAttached = false
	}
	if s.clip != nil {
		s.clip.Close()
	}
	s.srv.mu.Lock()
	files := s.files
	s.files = nil
	s.srv.mu.Unlock()
	if files != nil {
		files.Close()
	}
}
