package wire

import (
	"encoding/binary"
	"slices"
	"sync"
)

// The clipboard and file transfer messages, which a sender sends only to a
// peer whose Hello lists CapClipboard, CapFiles or CapServerFiles. They are
// numbered apart from the others so features added alongside them never
// take their values.
const (
	TypeClipboard Type = 32 + iota
	TypeFileStart
	TypeFileEntry
	TypeFileData
	TypeFileEnd
	TypeFileResult
)

// Clipboard is the sender's clipboard after it changed: text, a PNG image,
// or both. Skipped is the size of files it also held that were not sent, as
// together they exceed the clipboard's cap.
type Clipboard struct {
	Text    string
	PNG     []byte
	Skipped uint64
}

// FileKind says what a transfer's files are for.
type FileKind uint8

const (
	// FileDrop is files a user sends, for the receiver's drop folder:
	// dropped on the client's view or picked in it, or offered by the
	// server.
	FileDrop FileKind = iota + 1
	// FileClipboard is files copied to the sender's clipboard, for the
	// receiver's clipboard once all have arrived.
	FileClipboard
)

// FileStart opens transfer ID of Count entries holding Total bytes. Its
// entries, their data and its FileEnd follow in order.
type FileStart struct {
	ID    uint32
	Kind  FileKind
	Total uint64
	Count uint32
}

// FileEntry starts a file or folder of transfer ID at Path, relative and
// slash-separated, below an entry that came before it unless it is a top
// one. A file's Size bytes follow as FileData.
type FileEntry struct {
	ID      uint32
	Path    string
	Dir     bool
	Size    uint64
	Mode    uint32 // permission bits
	ModTime int64  // Unix nanoseconds, zero when unknown
}

// FileData is the next bytes of transfer ID's current file.
type FileData struct {
	ID   uint32
	Data []byte
	// OnWritten, when set, is called once Conn has finished writing Data to
	// its underlying writer so callers can recycle backing buffers.
	OnWritten func()
}

var fileDataPool = sync.Pool{
	New: func() any {
		return &FileData{Data: make([]byte, 0, chunkSize)}
	},
}

// ReleaseFileData returns a single-chunk FileData returned by Conn.Receive
// to the internal pool once its Data slice is no longer referenced.
func ReleaseFileData(fd *FileData) {
	if fd == nil || cap(fd.Data) != chunkSize || fd.OnWritten != nil {
		return
	}
	fd.ID = 0
	fd.Data = fd.Data[:0]
	fileDataPool.Put(fd)
}

// FileEnd ends transfer ID: complete, or abandoned with Error, after which
// the receiver removes what it wrote.
type FileEnd struct {
	ID    uint32
	Error string
}

// FileResult is the receiver's answer to transfer ID: kept, or refused or
// failed with Error, which also stops a sender still sending.
type FileResult struct {
	ID    uint32
	Error string
}

// MaxFileData is the most data a FileData carries, so each goes in one
// frame and a click waits at most for one.
const MaxFileData = chunkSize - 16

func (*Clipboard) Type() Type  { return TypeClipboard }
func (*FileStart) Type() Type  { return TypeFileStart }
func (*FileEntry) Type() Type  { return TypeFileEntry }
func (*FileData) Type() Type   { return TypeFileData }
func (*FileEnd) Type() Type    { return TypeFileEnd }
func (*FileResult) Type() Type { return TypeFileResult }

// isBulk reports whether t goes in the bulk lane, behind input and pictures.
func isBulk(t Type) bool {
	switch t {
	case TypeClipboard, TypeFileStart, TypeFileEntry, TypeFileData, TypeFileEnd:
		return true
	}
	return false
}

func (m *Clipboard) appendTo(b []byte) []byte {
	b = slices.Grow(b, uvarintLen(uint64(len(m.Text)))+len(m.Text)+uvarintLen(uint64(len(m.PNG)))+len(m.PNG)+uvarintLen(m.Skipped))
	b = appendString(b, m.Text)
	b = appendBytes(b, m.PNG)
	return binary.AppendUvarint(b, m.Skipped)
}

func (m *Clipboard) decode(d *decoder) {
	m.Text, m.PNG, m.Skipped = d.string(), d.bytes(), d.uvarint()
}

func (m *FileStart) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, m.ID)
	b = append(b, byte(m.Kind))
	b = binary.AppendUvarint(b, m.Total)
	return binary.AppendUvarint(b, uint64(m.Count))
}

func (m *FileStart) decode(d *decoder) {
	m.ID, m.Kind, m.Total, m.Count = d.uint32(), FileKind(d.byte()), d.uvarint(), uint32(d.uvarint())
}

func (m *FileEntry) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, m.ID)
	b = appendString(b, m.Path)
	b = appendBool(b, m.Dir)
	b = binary.AppendUvarint(b, m.Size)
	b = binary.AppendUvarint(b, uint64(m.Mode))
	return binary.BigEndian.AppendUint64(b, uint64(m.ModTime))
}

func (m *FileEntry) decode(d *decoder) {
	m.ID, m.Path, m.Dir, m.Size = d.uint32(), d.string(), d.bool(), d.uvarint()
	m.Mode, m.ModTime = uint32(d.uvarint()), d.int64()
}

func (m *FileData) appendTo(b []byte) []byte {
	b = slices.Grow(b, 4+uvarintLen(uint64(len(m.Data)))+len(m.Data))
	return appendBytes(binary.BigEndian.AppendUint32(b, m.ID), m.Data)
}

func (m *FileData) decode(d *decoder) { m.ID, m.Data = d.uint32(), d.bytes() }

func (m *FileEnd) appendTo(b []byte) []byte {
	return appendString(binary.BigEndian.AppendUint32(b, m.ID), m.Error)
}

func (m *FileEnd) decode(d *decoder) { m.ID, m.Error = d.uint32(), d.string() }

func (m *FileResult) appendTo(b []byte) []byte {
	return appendString(binary.BigEndian.AppendUint32(b, m.ID), m.Error)
}

func (m *FileResult) decode(d *decoder) { m.ID, m.Error = d.uint32(), d.string() }
