package server

import (
	"context"
	"errors"
	"time"

	"github.com/oneo-me/nsgo-remote/internal/transfer"
	"github.com/oneo-me/nsgo-remote/internal/wire"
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

// caps returns the features cfg offers the client.
func (cfg *Config) caps() wire.Capabilities {
	var caps wire.Capabilities
	if cfg.Clipboard != nil {
		caps |= wire.CapClipboard
	}
	if cfg.Files != nil && cfg.Files.DropDir != nil {
		caps |= wire.CapFiles
	}
	return caps
}

// startTransfers starts the session's transfers and clipboard for the
// features both ends take.
func (s *session) startTransfers(ctx context.Context, peer wire.Capabilities) {
	both := s.cfg.caps() & peer
	if both == 0 && !peer.Has(wire.CapServerFiles) {
		return
	}
	var opts transfer.Options
	if f := s.cfg.Files; f != nil {
		opts.TempDir, opts.Adjust = f.TempDir, f.Adjust
		if both.Has(wire.CapFiles) {
			opts.DropDir = f.DropDir
		}
	}
	if s.cfg.OnTransfer != nil {
		opts.OnProgress = func(p transfer.Progress) { s.cfg.OnTransfer(transferOf(p)) }
	}
	// The client numbers its transfers from 1.
	s.files = transfer.New(s.conn, opts, 2)
	if !both.Has(wire.CapClipboard) {
		return
	}
	apply := make(chan transfer.Content, 1)
	// A client keeping its clipboard one way takes none of this end's.
	noSend := s.peer.Has(wire.CapClipboardSendOnly)
	s.clip = transfer.NewClipboardSync(s.files, transfer.ClipboardOptions{
		NoSend: noSend,
		Apply: func(c transfer.Content) {
			select {
			case <-apply:
			default:
			}
			apply <- c
		},
	})
	s.clipDone = make(chan struct{})
	go s.clipboard(ctx, apply, !noSend)
}

// clipboard writes what the client sends to the session's clipboard and,
// with follow, follows the clipboard, from one goroutine.
func (s *session) clipboard(ctx context.Context, apply <-chan transfer.Content, follow bool) {
	defer close(s.clipDone)
	cb := s.cfg.Clipboard
	var tick <-chan time.Time
	if follow {
		ticker := time.NewTicker(clipboardPoll)
		defer ticker.Stop()
		tick = ticker.C
	}
	last, known := int64(0), false
	initial := true
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-apply:
			if cb.Write(ClipboardContent(c)) == nil {
				last, known = cb.ChangeCount()
				initial = false
			}
		case <-tick:
			n, ok := cb.ChangeCount()
			if !ok || (known && n == last) {
				continue
			}
			c, err := cb.Read()
			if err != nil {
				continue
			}
			last, known = n, true
			s.clip.Changed(transfer.Content(c), initial)
			initial = false
		}
	}
}

// CanSendFiles reports whether a session runs whose client takes files
// sent with SendFiles.
func (s *Server) CanSendFiles() bool {
	ss := s.cur.Load()
	return ss != nil && ss.files != nil && ss.peer.Has(wire.CapServerFiles)
}

// SendFiles sends the local files and folders at paths, folders with
// everything below them, to the running session's client, which puts them
// in its folder of received files, its user's downloads unless it says
// otherwise, beside what is there. It returns the transfer's ID at once;
// Config.OnTransfer hears its progress and how it ends, and CancelTransfer
// stops it. Ending the session cancels it, and the client removes what it
// wrote.
func (s *Server) SendFiles(paths []string) (uint32, error) {
	ss := s.cur.Load()
	switch {
	case ss == nil:
		return 0, ErrNoSession
	case ss.files == nil || !ss.peer.Has(wire.CapServerFiles):
		return 0, ErrNoFileReceive
	case len(paths) == 0:
		return 0, errors.New("server: no files to send")
	}
	return ss.files.Send(context.Background(), wire.FileDrop, paths, nil), nil
}

// CancelTransfer stops transfer id of the running session either way, and
// the end receiving it removes what it wrote.
func (s *Server) CancelTransfer(id uint32) {
	if ss := s.cur.Load(); ss != nil && ss.files != nil {
		ss.files.Cancel(id)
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
	if s.clipDone != nil {
		<-s.clipDone
	}
	if s.clip != nil {
		s.clip.Close()
	}
	if s.files != nil {
		s.files.Close()
	}
}
