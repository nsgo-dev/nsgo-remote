// Package transfer sends and receives files over a session's bulk lane, for
// files dropped on the client's view and files copied to either clipboard,
// and keeps the two clipboards in step.
package transfer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// MaxClipboard caps the files of one clipboard copy, which go eagerly; a
// larger copy sends none of them.
const MaxClipboard = 256 << 20

// progressEvery throttles progress reports of a transfer.
const progressEvery = 100 * time.Millisecond

// inboxSize bounds the received transfer messages waiting to be written, so
// a disk that stalls a moment holds up neither the picture nor input on the
// session's receive loop, while a long stall still stops the stream.
const inboxSize = 64

var (
	// ErrTooLarge reports clipboard files over MaxClipboard.
	ErrTooLarge = errors.New("transfer: the clipboard's files exceed 256 MB")
	// ErrCanceled reports a transfer canceled on either end.
	ErrCanceled = errors.New("transfer: canceled")
)

// Conn is the session connection transfers go over.
type Conn interface {
	Send(wire.Message) error
	SendBulk(context.Context, wire.Message) error
	Done() <-chan struct{}
}

// Progress is where a transfer is. Total is the size its start announced;
// Done says it ended, with Err nil once every file was kept.
type Progress struct {
	ID       uint32
	Kind     wire.FileKind
	Incoming bool
	Name     string // the entry being sent, slash-separated
	Bytes    int64
	Total    int64
	Done     bool
	Err      error
}

// Options are where received files go and who hears about transfers.
type Options struct {
	// DropDir returns the folder dropped files go into; nil refuses them.
	DropDir func() (string, error)
	// TempDir returns the folder under which the session keeps clipboard
	// files; nil uses os.TempDir.
	TempDir func() (string, error)
	// Adjust, when set, is called on each received file once written and
	// each folder once made, such as to give it another owner; an error
	// fails the transfer.
	Adjust func(path string, dir bool) error
	// OnProgress, when set, hears each transfer's progress from the
	// session's goroutines, at most every 100 ms and once as it ends. It
	// must not block.
	OnProgress func(Progress)
	// Windows makes received names ones Windows can create; it defaults to
	// this system's.
	Windows *bool
}

// Manager runs a session's transfers in both directions.
type Manager struct {
	conn Conn
	opts Options
	win  bool

	// inMu serializes work on incoming transfers, which the writer and
	// Cancel both do. lastIn caches the active incoming transfer under inMu
	// to avoid taking mu and hashing m.in on every FileData chunk.
	inMu   sync.Mutex
	lastIn *incoming
	// inbox carries received transfer messages to the writer, which stops
	// once stop is closed and it has written what waits.
	inbox    chan wire.Message
	stop     chan struct{}
	written  chan struct{}
	mu       sync.Mutex
	nextID   uint32
	out      map[uint32]*outgoing
	in       map[uint32]*incoming
	temp     string // this session's folder of clipboard files
	lastClip string // the folder of the clipboard files last kept
	closed   bool
	workers  sync.WaitGroup

	// clipboardFiles hears the paths of clipboard files once all arrived.
	clipboardFiles func(paths []string)
	// refuseClipboard refuses the other end's clipboard files.
	refuseClipboard bool
}

// New returns a manager on conn. One end numbers its transfers from 1 and
// the other from 2, both by 2, so an ID names one transfer in a session.
func New(conn Conn, opts Options, firstID uint32) *Manager {
	win := runtime.GOOS == "windows"
	if opts.Windows != nil {
		win = *opts.Windows
	}
	m := &Manager{
		conn: conn, opts: opts, win: win, nextID: firstID,
		out: map[uint32]*outgoing{}, in: map[uint32]*incoming{},
		inbox: make(chan wire.Message, inboxSize), stop: make(chan struct{}), written: make(chan struct{}),
	}
	go m.write()
	return m
}

// write writes received transfers in the order their messages came, off
// the session's receive loop.
func (m *Manager) write() {
	defer close(m.written)
	for {
		select {
		case msg := <-m.inbox:
			m.receive(msg)
		case <-m.stop:
			for {
				select {
				case msg := <-m.inbox:
					m.receive(msg)
				default:
					return
				}
			}
		}
	}
}

func (m *Manager) report(p Progress) {
	if m.opts.OnProgress != nil {
		m.opts.OnProgress(p)
	}
}

// entry is one file or folder to send.
type entry struct {
	src  string
	rel  string // slash-separated, under a top name
	dir  bool
	size int64
	mode fs.FileMode
	mod  time.Time
}

// collect lists the files and folders at paths, folders with everything
// below them, and their total size. Links to folders are skipped, so a loop
// of links ends; other entries that are not files are skipped too.
func collect(paths []string) ([]entry, int64, error) {
	var tops []entry
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, 0, err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			continue
		}
		tops = append(tops, entry{src: p, rel: filepath.Base(p), dir: info.IsDir(), size: info.Size(), mode: info.Mode(), mod: info.ModTime()})
	}
	names, dirs := make([]string, len(tops)), make([]bool, len(tops))
	for i, t := range tops {
		names[i], dirs[i] = t.rel, t.dir
	}
	names = uniqueTops(names, dirs)
	var out []entry
	var total int64
	for i, t := range tops {
		t.rel = names[i]
		if !t.dir {
			out = append(out, t)
			total += t.size
			continue
		}
		t.size = 0
		out = append(out, t)
		err := filepath.WalkDir(t.src, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path == t.src {
				return nil
			}
			info, err := os.Stat(path) // through links
			if err != nil {
				return nil // a broken link
			}
			if d.Type()&fs.ModeSymlink != 0 && info.IsDir() {
				return nil
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(t.src, path)
			if err != nil {
				return err
			}
			e := entry{src: path, rel: t.rel + "/" + filepath.ToSlash(rel), dir: info.IsDir(), mode: info.Mode(), mod: info.ModTime()}
			if !e.dir {
				e.size = info.Size()
				total += e.size
			}
			out = append(out, e)
			return nil
		})
		if err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

// Size returns the total size of the files at paths and below them.
func Size(paths []string) (int64, error) {
	_, total, err := collect(paths)
	return total, err
}

// outgoing is a transfer this end sends.
type outgoing struct {
	cancel context.CancelFunc
	result chan string // the receiver's FileResult
	// refused is the receiver's error once it stopped the transfer.
	mu      sync.Mutex
	refused string
}

// Send sends the files and folders at paths as a transfer of kind and
// returns its ID at once; done, when set, hears how it ended. A clipboard
// transfer over MaxClipboard fails with ErrTooLarge before it starts.
func (m *Manager) Send(ctx context.Context, kind wire.FileKind, paths []string, done func(error)) uint32 {
	ctx, cancel := context.WithCancel(ctx)
	o := &outgoing{cancel: cancel, result: make(chan string, 1)}
	m.mu.Lock()
	id := m.nextID
	m.nextID += 2
	if m.closed {
		m.mu.Unlock()
		cancel()
		go m.finish(id, kind, 0, 0, ErrCanceled, done)
		return id
	}
	m.out[id] = o
	m.workers.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.workers.Done()
		m.run(ctx, id, kind, paths, o, done)
	}()
	return id
}

// SendNow sends a transfer as Send does but returns once it ends, with how
// it ended.
func (m *Manager) SendNow(ctx context.Context, kind wire.FileKind, paths []string) error {
	ch := make(chan error, 1)
	m.Send(ctx, kind, paths, func(err error) { ch <- err })
	return <-ch
}

func (m *Manager) finish(id uint32, kind wire.FileKind, bytes, total int64, err error, done func(error)) {
	m.report(Progress{ID: id, Kind: kind, Bytes: bytes, Total: total, Done: true, Err: err})
	if done != nil {
		done(err)
	}
}

func (m *Manager) run(ctx context.Context, id uint32, kind wire.FileKind, paths []string, o *outgoing, done func(error)) {
	defer func() {
		o.cancel()
		m.mu.Lock()
		delete(m.out, id)
		m.mu.Unlock()
	}()
	var sent, total int64
	err := func() error {
		entries, t, err := collect(paths)
		if err != nil {
			return err
		}
		total = t
		if kind == wire.FileClipboard && total > MaxClipboard {
			return ErrTooLarge
		}
		err = m.sendEntries(ctx, id, kind, entries, total, &sent)
		if err == nil {
			select {
			case r := <-o.result:
				return remoteErr(r)
			case <-m.conn.Done():
				return ErrCanceled
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		o.mu.Lock()
		refused := o.refused
		o.mu.Unlock()
		if refused != "" {
			return remoteErr(refused)
		}
		if ctx.Err() != nil {
			// Tell the receiver to remove what it wrote.
			sendCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			m.conn.SendBulk(sendCtx, &wire.FileEnd{ID: id, Error: "canceled"})
			stop()
			return ErrCanceled
		}
		return err
	}()
	m.finish(id, kind, sent, total, err, done)
}

// remoteErr is the error the other end answered a transfer with, nil when
// it kept every file.
func remoteErr(reason string) error {
	switch reason {
	case "":
		return nil
	case ErrCanceled.Error():
		return ErrCanceled
	}
	return errors.New(reason)
}

func (m *Manager) sendEntries(ctx context.Context, id uint32, kind wire.FileKind, entries []entry, total int64, sent *int64) error {
	send := func(msg wire.Message) error { return m.conn.SendBulk(ctx, msg) }
	if err := send(&wire.FileStart{ID: id, Kind: kind, Total: uint64(total), Count: uint32(len(entries))}); err != nil {
		return err
	}
	var last time.Time
	progress := func(name string) {
		if m.opts.OnProgress == nil {
			return
		}
		if now := time.Now(); now.Sub(last) >= progressEvery {
			last = now
			m.report(Progress{ID: id, Kind: kind, Name: name, Bytes: *sent, Total: total})
		}
	}
	for _, e := range entries {
		var mod int64
		if !e.mod.IsZero() {
			mod = e.mod.UnixNano()
		}
		if err := send(&wire.FileEntry{ID: id, Path: e.rel, Dir: e.dir, Size: uint64(e.size), Mode: uint32(e.mode.Perm()), ModTime: mod}); err != nil {
			return err
		}
		progress(e.rel)
		if e.dir {
			continue
		}
		if err := m.sendFile(ctx, id, e, sent, func() { progress(e.rel) }); err != nil {
			return err
		}
	}
	return send(&wire.FileEnd{ID: id})
}

// fileWriterPool reuses 128 KiB bufio.Writers for incoming file transfers so
// 16 KiB FileData chunks coalesce into fewer write syscalls.
var fileWriterPool = sync.Pool{
	New: func() any { return bufio.NewWriterSize(nil, 128<<10) },
}

// sendSlabSize reads up to 8 FileData chunks per syscall while bounding memory
// retained in flight by the bulk queue.
const sendSlabSize = wire.MaxFileData * 8

type sendSlab struct {
	buf     [sendSlabSize]byte
	msgs    [8]wire.FileData
	refs    atomic.Int32
	release func()
}

func (s *sendSlab) put() {
	if s.refs.Add(-1) == 0 {
		sendSlabPool.Put(s)
	}
}

var sendSlabPool sync.Pool

func getSendSlab() *sendSlab {
	if v := sendSlabPool.Get(); v != nil {
		return v.(*sendSlab)
	}
	s := &sendSlab{}
	s.release = s.put
	return s
}

func (m *Manager) sendFile(ctx context.Context, id uint32, e entry, sent *int64, progress func()) error {
	f, err := os.Open(e.src)
	if err != nil {
		return err
	}
	defer f.Close()
	rem := e.size
	for {
		slabLen := sendSlabSize
		if rem > 0 && rem < int64(slabLen) {
			slabLen = int(rem)
		}
		// Each slab is sliced into immutable FileData payloads kept by the
		// bulk queue until wire.Conn writes them and invokes OnWritten.
		slab := getSendSlab()
		n, err := io.ReadFull(f, slab.buf[:slabLen])
		if n > 0 {
			chunks := (n + wire.MaxFileData - 1) / wire.MaxFileData
			slab.refs.Store(int32(chunks))
			for i, off := 0, 0; off < n; i, off = i+1, off+wire.MaxFileData {
				end := min(off+wire.MaxFileData, n)
				slab.msgs[i] = wire.FileData{ID: id, Data: slab.buf[off:end:end], OnWritten: slab.release}
				if serr := m.conn.SendBulk(ctx, &slab.msgs[i]); serr != nil {
					if slab.refs.Add(-int32(chunks-i)) == 0 {
						sendSlabPool.Put(slab)
					}
					return serr
				}
				chunkN := int64(end - off)
				*sent += chunkN
				rem -= chunkN
				progress()
			}
		} else {
			sendSlabPool.Put(slab)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// incoming is a transfer this end receives.
type incoming struct {
	id      uint32
	kind    wire.FileKind
	total   int64
	bytes   int64
	base    string            // the folder its top entries go in
	tops    map[string]string // a top name the sender gave → the path made
	created []string          // the top paths made, in order
	file    *os.File
	bw      *bufio.Writer
	path    string // the file being written
	mod     int64
	name    string
	failed  bool
	last    time.Time
}

// Handle takes a transfer message the session received and reports
// whether it was one. Received files are written in the background, and
// Handle waits only while that falls far behind.
func (m *Manager) Handle(msg wire.Message) bool {
	switch msg := msg.(type) {
	case *wire.FileResult:
		m.mu.Lock()
		o := m.out[msg.ID]
		m.mu.Unlock()
		if o != nil {
			if msg.Error != "" {
				o.mu.Lock()
				o.refused = msg.Error
				o.mu.Unlock()
				o.cancel()
			}
			select {
			case o.result <- msg.Error:
			default:
			}
		}
	case *wire.FileStart, *wire.FileEntry, *wire.FileData, *wire.FileEnd:
		select {
		case m.inbox <- msg:
		case <-m.stop:
		}
	default:
		return false
	}
	return true
}

// receive takes a message of an incoming transfer.
func (m *Manager) receive(msg wire.Message) {
	m.inMu.Lock()
	defer m.inMu.Unlock()
	switch msg := msg.(type) {
	case *wire.FileStart:
		m.start(msg)
	case *wire.FileEntry:
		if in := m.incomingLocked(msg.ID); in != nil && !in.failed {
			if err := m.entry(in, msg); err != nil {
				m.fail(in, err, true)
			}
		}
	case *wire.FileData:
		if in := m.incomingLocked(msg.ID); in != nil && !in.failed {
			if err := m.data(in, msg.Data); err != nil {
				m.fail(in, err, true)
			}
		}
		wire.ReleaseFileData(msg)
	case *wire.FileEnd:
		if in := m.incomingLocked(msg.ID); in != nil {
			m.end(in, msg.Error)
		}
	}
}

func (m *Manager) incomingLocked(id uint32) *incoming {
	if m.lastIn != nil && m.lastIn.id == id {
		return m.lastIn
	}
	m.mu.Lock()
	in := m.in[id]
	m.mu.Unlock()
	if in != nil {
		m.lastIn = in
	}
	return in
}

func (m *Manager) start(msg *wire.FileStart) {
	in := &incoming{id: msg.ID, kind: msg.Kind, total: int64(msg.Total), tops: map[string]string{}}
	m.mu.Lock()
	if m.closed || m.in[msg.ID] != nil {
		m.mu.Unlock()
		return
	}
	m.in[msg.ID] = in
	m.mu.Unlock()
	m.lastIn = in
	var err error
	switch msg.Kind {
	case wire.FileDrop:
		if m.opts.DropDir == nil {
			err = errors.New("this end takes no dropped files")
			break
		}
		in.base, err = m.opts.DropDir()
		if err == nil {
			err = os.MkdirAll(in.base, 0o755)
		}
	case wire.FileClipboard:
		m.mu.Lock()
		refuse := m.refuseClipboard
		m.mu.Unlock()
		if refuse {
			err = errors.New("this end takes no clipboard files")
			break
		}
		if in.total > MaxClipboard {
			err = ErrTooLarge
			break
		}
		var temp string
		if temp, err = m.tempDir(); err == nil {
			in.base = filepath.Join(temp, fmt.Sprint(msg.ID))
			err = os.Mkdir(in.base, 0o700)
		}
	default:
		err = fmt.Errorf("a transfer of unknown kind %d", msg.Kind)
	}
	if err != nil {
		m.fail(in, err, true)
		return
	}
	m.progress(in, true)
}

// tempDir returns this session's folder of clipboard files, made on first
// use.
func (m *Manager) tempDir() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.temp != "" {
		return m.temp, nil
	}
	parent := os.TempDir()
	if m.opts.TempDir != nil {
		p, err := m.opts.TempDir()
		if err != nil {
			return "", err
		}
		parent = p
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(parent, "nsgo-remote-")
	if err != nil {
		return "", err
	}
	// The clipboard hands back the path it was given; resolve links such
	// as macOS's /var so it compares equal.
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	m.temp = dir
	return dir, nil
}

func (m *Manager) entry(in *incoming, msg *wire.FileEntry) error {
	if err := m.closeFile(in); err != nil {
		return err
	}
	parts, err := splitPath(msg.Path, m.win)
	if err != nil {
		return err
	}
	in.name = msg.Path
	perm := fs.FileMode(msg.Mode).Perm() | 0o600
	var path string
	if len(parts) == 1 {
		if _, ok := in.tops[parts[0]]; ok {
			return fmt.Errorf("transfer: %q sent twice", msg.Path)
		}
		var f *os.File
		path, f, err = createUnique(in.base, parts[0], msg.Dir, perm)
		if err != nil {
			return err
		}
		in.tops[parts[0]] = path
		in.created = append(in.created, path)
		in.file = f
	} else {
		top, ok := in.tops[parts[0]]
		if !ok {
			return fmt.Errorf("transfer: %q is below no folder sent", msg.Path)
		}
		path = filepath.Join(append([]string{top}, parts[1:]...)...)
		if msg.Dir {
			err = os.Mkdir(path, 0o755)
		} else {
			in.file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		}
		if err != nil {
			return err
		}
	}
	if msg.Dir {
		return m.adjust(path, true)
	}
	bw := fileWriterPool.Get().(*bufio.Writer)
	bw.Reset(in.file)
	in.bw = bw
	in.path, in.mod = path, msg.ModTime
	return nil
}

func (m *Manager) adjust(path string, dir bool) error {
	if m.opts.Adjust == nil {
		return nil
	}
	return m.opts.Adjust(path, dir)
}

// closeFile closes the file being written, sets its time and adjusts it.
func (m *Manager) closeFile(in *incoming) error {
	if in.file == nil {
		return nil
	}
	var flushErr error
	if in.bw != nil {
		flushErr = in.bw.Flush()
		in.bw.Reset(nil)
		fileWriterPool.Put(in.bw)
		in.bw = nil
	}
	err := in.file.Close()
	in.file = nil
	if flushErr != nil {
		return flushErr
	}
	if err != nil {
		return err
	}
	if in.mod != 0 {
		t := time.Unix(0, in.mod)
		os.Chtimes(in.path, t, t)
	}
	return m.adjust(in.path, false)
}

func (m *Manager) data(in *incoming, b []byte) error {
	if in.file == nil {
		return errors.New("transfer: data outside a file")
	}
	if in.kind == wire.FileClipboard && in.bytes+int64(len(b)) > MaxClipboard {
		return ErrTooLarge
	}
	var err error
	if in.bw != nil {
		_, err = in.bw.Write(b)
	} else {
		_, err = in.file.Write(b)
	}
	if err != nil {
		return err
	}
	in.bytes += int64(len(b))
	m.progress(in, false)
	return nil
}

func (m *Manager) progress(in *incoming, force bool) {
	if m.opts.OnProgress == nil {
		return
	}
	if now := time.Now(); force || now.Sub(in.last) >= progressEvery {
		in.last = now
		m.report(Progress{ID: in.id, Kind: in.kind, Incoming: true, Name: in.name, Bytes: in.bytes, Total: in.total})
	}
}

// fail stops receiving in, removes what it wrote and, when tell is set,
// tells the sender why.
func (m *Manager) fail(in *incoming, err error, tell bool) {
	if in.failed {
		return
	}
	in.failed = true
	if m.lastIn == in {
		m.lastIn = nil
	}
	m.mu.Lock()
	if m.in[in.id] == in {
		delete(m.in, in.id)
	}
	m.mu.Unlock()
	m.discard(in)
	if tell {
		m.conn.Send(&wire.FileResult{ID: in.id, Error: err.Error()})
	}
	m.report(Progress{ID: in.id, Kind: in.kind, Incoming: true, Name: in.name, Bytes: in.bytes, Total: in.total, Done: true, Err: err})
}

func (m *Manager) discard(in *incoming) {
	if in.bw != nil {
		in.bw.Reset(nil)
		fileWriterPool.Put(in.bw)
		in.bw = nil
	}
	if in.file != nil {
		in.file.Close()
		in.file = nil
	}
	for _, p := range in.created {
		removeAll(p)
	}
	if in.kind == wire.FileClipboard && in.base != "" {
		removeAll(in.base)
	}
	in.created = nil
}

// removeAll removes path, trying again for a while in the background when
// it fails, as Windows refuses while a scanner still holds a new file.
func removeAll(path string) {
	if os.RemoveAll(path) == nil {
		return
	}
	go func() {
		for range 20 {
			time.Sleep(100 * time.Millisecond)
			if os.RemoveAll(path) == nil {
				return
			}
		}
	}()
}

func (m *Manager) end(in *incoming, reason string) {
	if m.lastIn == in {
		m.lastIn = nil
	}
	m.mu.Lock()
	delete(m.in, in.id)
	m.mu.Unlock()
	if in.failed {
		return
	}
	if reason != "" {
		err := ErrCanceled
		if reason != "canceled" {
			err = errors.New(reason)
		}
		m.fail(in, err, false)
		return
	}
	if err := m.closeFile(in); err != nil {
		m.fail(in, err, true)
		return
	}
	m.conn.Send(&wire.FileResult{ID: in.id})
	m.report(Progress{ID: in.id, Kind: in.kind, Incoming: true, Bytes: in.bytes, Total: in.total, Done: true})
	if in.kind != wire.FileClipboard {
		return
	}
	m.mu.Lock()
	prev := m.lastClip
	m.lastClip = in.base
	hear := m.clipboardFiles
	m.mu.Unlock()
	if prev != "" {
		removeAll(prev) // the clipboard holds newer files now
	}
	if hear != nil {
		hear(in.created)
	}
}

// Cancel cancels transfer id, either way.
func (m *Manager) Cancel(id uint32) {
	m.mu.Lock()
	o, in := m.out[id], m.in[id]
	m.mu.Unlock()
	if o != nil {
		o.cancel()
	}
	if in != nil {
		m.inMu.Lock()
		if !in.failed {
			m.fail(in, ErrCanceled, true)
		}
		m.inMu.Unlock()
	}
}

// Close cancels every transfer, removes the files of those still arriving
// and the session's clipboard files, and waits for the senders. Call it
// once the session stopped receiving: what it received by then is written
// first, so a transfer that ended is kept.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	outs := make([]*outgoing, 0, len(m.out))
	for _, o := range m.out {
		outs = append(outs, o)
	}
	m.mu.Unlock()
	for _, o := range outs {
		o.cancel()
	}
	close(m.stop)
	<-m.written
	m.mu.Lock()
	ins := make([]*incoming, 0, len(m.in))
	for _, in := range m.in {
		ins = append(ins, in)
	}
	m.in = map[uint32]*incoming{}
	temp := m.temp
	m.mu.Unlock()
	m.inMu.Lock()
	for _, in := range ins {
		if !in.failed {
			m.fail(in, ErrCanceled, false)
		}
	}
	m.inMu.Unlock()
	m.workers.Wait()
	if temp != "" {
		removeAll(temp)
	}
}
