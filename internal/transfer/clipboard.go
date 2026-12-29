package transfer

import (
	"context"
	"crypto/sha256"
	"errors"
	"hash"
	"slices"
	"sync"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// Content is what a clipboard holds that the session carries: text, a PNG
// image, or local files and folders, which go in place of the others.
type Content struct {
	Text  string
	PNG   []byte
	Files []string
}

// Empty reports whether c holds nothing the session carries.
func (c Content) Empty() bool { return c.Text == "" && len(c.PNG) == 0 && len(c.Files) == 0 }

type fingerprint [sha256.Size]byte

type fpHasher struct {
	h   hash.Hash
	buf [8192]byte
	tag [2]byte
	sum [sha256.Size]byte
}

var fpHasherPool = sync.Pool{
	New: func() any { return &fpHasher{h: sha256.New()} },
}

func (fh *fpHasher) writeString(s string) {
	for len(s) > 0 {
		n := copy(fh.buf[:], s)
		fh.h.Write(fh.buf[:n])
		s = s[n:]
	}
}

func (c Content) fingerprint() fingerprint {
	fh := fpHasherPool.Get().(*fpHasher)
	fh.h.Reset()
	if len(c.Files) > 0 {
		fh.tag[0] = 'F'
		fh.h.Write(fh.tag[:1])
		fh.tag[0] = 0
		for _, f := range c.Files {
			fh.writeString(f)
			fh.h.Write(fh.tag[:1])
		}
	} else {
		fh.tag[0] = 'T'
		fh.h.Write(fh.tag[:1])
		fh.writeString(c.Text)
		fh.tag[0], fh.tag[1] = 0, 'P'
		fh.h.Write(fh.tag[:2])
		fh.h.Write(c.PNG)
	}
	fh.h.Sum(fh.sum[:0])
	fp := fingerprint(fh.sum)
	fpHasherPool.Put(fh)
	return fp
}

// ClipboardOptions are how a ClipboardSync reaches this end's clipboard.
type ClipboardOptions struct {
	// Apply puts the other end's content on this end's clipboard. It must
	// not block.
	Apply func(Content)
	// OnSkip, when set, hears clipboard files of size bytes left behind
	// as they exceed MaxClipboard: copied on this end, or on the other
	// when remote is set.
	OnSkip func(size int64, remote bool)
	// NoSend keeps this end's clipboard from the other end, and NoReceive
	// the other's from this end, refusing its clipboard files.
	NoSend, NoReceive bool
	// NoFiles refuses the other end's clipboard files alone.
	NoFiles bool
}

// ClipboardSync keeps this end's clipboard and the other's in step: it
// sends what this end's clipboard takes, newest first, and applies what
// the other end sends, never sending back what it applied.
type ClipboardSync struct {
	m    *Manager
	conn Conn
	opts ClipboardOptions

	mu          sync.Mutex
	pending     *Content
	cancel      context.CancelFunc // the clipboard transfer running
	lastSent    fingerprint
	lastApplied fingerprint
	wake        chan struct{}
	stop        context.CancelFunc
	done        chan struct{}
	ctx         context.Context
}

// NewClipboardSync starts keeping the clipboards in step over m's
// connection, receiving clipboard files through m.
func NewClipboardSync(m *Manager, opts ClipboardOptions) *ClipboardSync {
	ctx, stop := context.WithCancel(context.Background())
	s := &ClipboardSync{m: m, conn: m.conn, opts: opts, wake: make(chan struct{}, 1), stop: stop, done: make(chan struct{}), ctx: ctx}
	m.mu.Lock()
	if opts.NoReceive || opts.NoFiles {
		m.refuseClipboard = true
	} else {
		m.clipboardFiles = s.applyFiles
	}
	m.mu.Unlock()
	go s.run()
	return s
}

// Changed tells s this end's clipboard now holds c. It returns at once;
// content s applied itself or last sent is not sent again. The content a
// session starts with goes as initial, without its files, so a stale copy
// of large files does not travel each time a session starts.
func (s *ClipboardSync) Changed(c Content, initial bool) {
	if s.opts.NoSend {
		return
	}
	if initial {
		c.Files = nil
	}
	if c.Empty() {
		return
	}
	fp := c.fingerprint()
	s.mu.Lock()
	defer s.mu.Unlock()
	if fp == s.lastApplied || fp == s.lastSent {
		return
	}
	// The other end holds c from now, not what was applied.
	s.lastSent, s.lastApplied = fp, fingerprint{}
	s.pending = &c
	if s.cancel != nil {
		s.cancel() // a newer copy replaces the files still going
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Handle takes a Clipboard message the session received and reports
// whether it was one.
func (s *ClipboardSync) Handle(msg wire.Message) bool {
	m, ok := msg.(*wire.Clipboard)
	if !ok {
		return false
	}
	if s.opts.NoReceive {
		return true
	}
	if m.Skipped > 0 && s.opts.OnSkip != nil {
		s.opts.OnSkip(int64(m.Skipped), true)
	}
	s.apply(Content{Text: m.Text, PNG: m.PNG})
	return true
}

func (s *ClipboardSync) applyFiles(paths []string) {
	s.apply(Content{Files: slices.Clone(paths)})
}

func (s *ClipboardSync) apply(c Content) {
	if c.Empty() {
		return
	}
	s.mu.Lock()
	s.lastApplied = c.fingerprint()
	s.lastSent = fingerprint{}
	s.mu.Unlock()
	s.opts.Apply(c)
}

// Close stops sending and waits for the clipboard transfer running.
func (s *ClipboardSync) Close() {
	s.stop()
	<-s.done
}

func (s *ClipboardSync) run() {
	defer close(s.done)
	for {
		select {
		case <-s.wake:
		case <-s.ctx.Done():
			return
		case <-s.conn.Done():
			return
		}
		s.mu.Lock()
		c := s.pending
		s.pending = nil
		ctx, cancel := context.WithCancel(s.ctx)
		s.cancel = cancel
		s.mu.Unlock()
		if c != nil {
			s.send(ctx, *c)
		}
		cancel()
	}
}

// send sends c, its files whole within the cap, or else its text and image
// with the size of the files left behind. The transfer goes from this
// goroutine, so what is copied next follows it in order.
func (s *ClipboardSync) send(ctx context.Context, c Content) {
	if len(c.Files) > 0 {
		size, err := Size(c.Files)
		if err != nil {
			return
		}
		if size <= MaxClipboard {
			err := s.m.SendNow(ctx, wire.FileClipboard, c.Files)
			if err != nil && !errors.Is(err, ErrCanceled) {
				s.forget(c)
			}
			return
		}
		if s.opts.OnSkip != nil {
			s.opts.OnSkip(size, false)
		}
		s.conn.SendBulk(ctx, &wire.Clipboard{Text: c.Text, Skipped: uint64(size)})
		return
	}
	if err := s.conn.SendBulk(ctx, &wire.Clipboard{Text: c.Text, PNG: c.PNG}); err != nil {
		s.forget(c)
	}
}

// forget lets c go again after it failed, should it be copied anew.
func (s *ClipboardSync) forget(c Content) {
	fp := c.fingerprint()
	s.mu.Lock()
	if s.lastSent == fp {
		s.lastSent = fingerprint{}
	}
	s.mu.Unlock()
}
