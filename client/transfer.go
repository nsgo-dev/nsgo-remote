package client

import (
	"context"
	"errors"
	"runtime"
	"sync"

	"github.com/nsgo-dev/nsgo-remote/internal/folders"
	"github.com/nsgo-dev/nsgo-remote/internal/transfer"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// MaxClipboardFiles caps the files of one clipboard copy, which go to the
// other end as soon as they are copied; a larger copy sends none of them.
const MaxClipboardFiles = transfer.MaxClipboard

var (
	// ErrNoFileDrop reports a server that takes no dropped files.
	ErrNoFileDrop = errors.New("client: the server takes no dropped files")
	// ErrCanceled reports a transfer canceled on either end or by the
	// session ending.
	ErrCanceled = transfer.ErrCanceled
)

// Transfer is where a file transfer is: files sent with SendFiles or by the
// server's user, or the files of a clipboard copy either way. Done says it
// ended, with Err nil once every file was kept.
type Transfer struct {
	ID        uint32
	Clipboard bool
	// Incoming says the files come from the server.
	Incoming     bool
	Name         string // the entry being sent, slash-separated
	Bytes, Total int64
	Done         bool
	Err          error
}

// ClipboardSkip reports a clipboard copy whose files, Size bytes together,
// stayed behind because they exceed MaxClipboardFiles: copied on this end,
// or on the server when Remote is set. Its text, if any, still went.
type ClipboardSkip struct {
	Size   int64
	Remote bool
}

// ClipboardMode says which way a session keeps the clipboards in step.
type ClipboardMode uint8

const (
	// ClipboardBoth sends each end's copies to the other.
	ClipboardBoth ClipboardMode = iota
	// ClipboardOff leaves the clipboards apart.
	ClipboardOff
	// ClipboardClientToServer sends this end's copies to the server and
	// takes none of its.
	ClipboardClientToServer
	// ClipboardServerToClient takes the server's copies and sends none of
	// this end's.
	ClipboardServerToClient
)

// sends reports whether m sends this end's copies to the server.
func (m ClipboardMode) sends() bool { return m == ClipboardBoth || m == ClipboardClientToServer }

// receives reports whether m takes the server's copies.
func (m ClipboardMode) receives() bool { return m == ClipboardBoth || m == ClipboardServerToClient }

// ClipboardContent is what one copy put on a clipboard: text, a PNG picture,
// or both.
type ClipboardContent struct {
	Text string
	PNG  []byte
}

// clipboardContent is what a clipboard holds that the session carries.
type clipboardContent = transfer.Content

// clipboardInbox holds the newest content from the server until a view
// puts it on this end's clipboard.
type clipboardInbox struct {
	mu      sync.Mutex
	pending *clipboardContent
	notify  func()
}

func (b *clipboardInbox) put(c clipboardContent) {
	b.mu.Lock()
	b.pending = &c
	notify := b.notify
	b.mu.Unlock()
	if notify != nil {
		notify()
	}
}

// take returns the content waiting, if any.
func (b *clipboardInbox) take() (clipboardContent, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		return clipboardContent{}, false
	}
	c := *b.pending
	b.pending = nil
	return c, true
}

// attach makes notify hear content as it arrives, nil detaching it, and
// calls it at once when content waits.
func (b *clipboardInbox) attach(notify func()) {
	b.mu.Lock()
	b.notify = notify
	waiting := b.pending != nil
	b.mu.Unlock()
	if waiting && notify != nil {
		notify()
	}
}

// startTransfers starts the session's transfers and clipboard for the
// features both ends take.
func (s *Session) startTransfers(local wire.Capabilities) {
	both := local & s.caps
	receive := local.Has(wire.CapServerFiles)
	if both == 0 && !receive {
		return
	}
	opts := transfer.Options{}
	if receive {
		opts.DropDir = s.cfg.receiveDir()
	}
	if s.cfg.OnTransfer != nil {
		opts.OnProgress = func(p transfer.Progress) {
			s.cfg.OnTransfer(Transfer{
				ID: p.ID, Clipboard: p.Kind == wire.FileClipboard, Incoming: p.Incoming,
				Name: p.Name, Bytes: p.Bytes, Total: p.Total, Done: p.Done, Err: p.Err,
			})
		}
	}
	s.files = transfer.New(s.conn, opts, 1)
	if !both.Has(wire.CapClipboard) {
		return
	}
	apply := s.inbox.put
	if on := s.cfg.OnClipboard; on != nil {
		apply = func(c clipboardContent) { on(ClipboardContent{Text: c.Text, PNG: c.PNG}) }
	}
	s.clip = transfer.NewClipboardSync(s.files, transfer.ClipboardOptions{
		NoSend:    !s.cfg.Clipboard.sends() || !s.CanControl() || s.caps.Has(wire.CapClipboardSendOnly),
		NoReceive: !s.cfg.Clipboard.receives(),
		Apply:     apply,
		NoFiles:   s.cfg.OnClipboard != nil,
		OnSkip: func(size int64, remote bool) {
			if s.cfg.OnClipboardSkip != nil {
				s.cfg.OnClipboardSkip(ClipboardSkip{Size: size, Remote: remote})
			}
		},
	})
}

// receiveDir returns the folder files from the server go into, or nil when
// the session takes none.
func (cfg *Config) receiveDir() func() (string, error) {
	switch {
	case cfg.NoReceiveFiles:
		return nil
	case cfg.ReceiveDir != nil:
		return cfg.ReceiveDir
	case runtime.GOOS == "ios" || runtime.GOOS == "android":
		return nil
	}
	return folders.Downloads
}

// ReceivesFiles reports whether the session takes files the server's user
// sends.
func (s *Session) ReceivesFiles() bool { return s.files != nil && s.cfg.receiveDir() != nil }

// handleTransfer takes a clipboard or file message from the server.
func (s *Session) handleTransfer(m wire.Message) {
	if s.files != nil && s.files.Handle(m) {
		return
	}
	if s.clip != nil {
		s.clip.Handle(m)
	}
}

// stopTransfers ends the session's transfers once it stopped receiving.
func (s *Session) stopTransfers() {
	if s.clip != nil {
		s.clip.Close()
	}
	if s.files != nil {
		s.files.Close()
	}
}

// CanSendFiles reports whether the server takes files sent with SendFiles and
// the session is not read-only.
func (s *Session) CanSendFiles() bool {
	return !s.ReadOnly() && s.files != nil && s.caps.Has(wire.CapFiles)
}

// SyncsClipboard reports whether the session keeps the two clipboards in
// step, either way.
func (s *Session) SyncsClipboard() bool { return s.clip != nil }

// SendsClipboard reports whether the session sends this end's copies to
// the server.
func (s *Session) SendsClipboard() bool {
	return s.clip != nil && s.cfg.Clipboard.sends() && !s.ReadOnly() && !s.caps.Has(wire.CapClipboardSendOnly)
}

// SendClipboard puts c on the server's clipboard, for an app that keeps the
// clipboards apart with Config.OnClipboard. It returns at once.
func (s *Session) SendClipboard(c ClipboardContent) error {
	if !s.SendsClipboard() {
		return errors.ErrUnsupported
	}
	s.clip.Changed(clipboardContent{Text: c.Text, PNG: c.PNG}, false)
	return nil
}

// SendFiles sends the local files and folders at paths, folders with
// everything below them, into the server's drop folder, its signed-in
// user's desktop unless its host says otherwise, beside what is there. It
// returns the transfer's ID at once; Config.OnTransfer hears its progress
// and how it ends, and CancelTransfer stops it. Ending the session cancels
// it, and the server removes what it wrote.
func (s *Session) SendFiles(paths []string) (uint32, error) {
	if s.ReadOnly() {
		return 0, errors.ErrUnsupported
	}
	if !s.CanSendFiles() {
		return 0, ErrNoFileDrop
	}
	if len(paths) == 0 {
		return 0, errors.New("client: no files to send")
	}
	return s.files.Send(context.Background(), wire.FileDrop, paths, nil), nil
}

// CancelTransfer stops transfer id either way, and the end receiving it
// removes what it wrote.
func (s *Session) CancelTransfer(id uint32) {
	if s.files != nil {
		s.files.Cancel(id)
	}
}

// clipboardChanged tells the session this end's clipboard now holds c.
func (s *Session) clipboardChanged(c clipboardContent, initial bool) {
	if s.clip != nil && !s.ReadOnly() {
		s.clip.Changed(c, initial)
	}
}
