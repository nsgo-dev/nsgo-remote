// Package pipewire receives streams from PipeWire through libpipewire, by
// purego: a video stream's newest picture of each cycle and the cursor
// metadata sent apart from it, and the sound of the default output.
package pipewire

import (
	"encoding/binary"
	"errors"
)

// SPA's types, parameters and keys the stream uses, from the spa-0.2
// headers.
const (
	typeID        = 3
	typeInt       = 4
	typeArray     = 13
	typeRectangle = 10
	typeFraction  = 11
	typeObject    = 15
	typeChoice    = 19

	choiceNone  = 0
	choiceRange = 1
	choiceEnum  = 3
	choiceFlags = 4

	objectFormat       = 0x40003
	objectParamBuffers = 0x40004
	objectParamMeta    = 0x40005

	paramEnumFormat = 3
	paramFormat     = 4
	paramBuffers    = 5
	paramMeta       = 6

	formatMediaType      = 1
	formatMediaSubtype   = 2
	formatVideoFormat    = 0x20001
	formatVideoSize      = 0x20003
	formatVideoFramerate = 0x20004

	mediaTypeAudio  = 1
	mediaTypeVideo  = 2
	mediaSubtypeRaw = 1

	formatAudioFormat   = 0x10001
	formatAudioRate     = 0x10003
	formatAudioChannels = 0x10004
	formatAudioPosition = 0x10005

	// audioF32LE is SPA_AUDIO_FORMAT_F32_LE; channelFL and channelFR are
	// the front left and right of enum spa_audio_channel.
	audioF32LE = 0x11b
	channelFL  = 3
	channelFR  = 4

	buffersBuffers  = 1
	buffersDataType = 6
	metaType        = 1
	metaSize        = 2

	metaHeader = 1
	metaCursor = 5

	dataMemPtr = 1
	dataMemFd  = 2
)

// Video formats, SPA's enum spa_video_format, as bytes lie in memory.
const (
	FormatRGBx = 7
	FormatBGRx = 8
	FormatRGBA = 11
	FormatBGRA = 12
	FormatARGB = 13
	FormatABGR = 14
)

// sizes of SPA's metadata structures.
const (
	metaHeaderSize = 32
	metaCursorSize = 28
	metaBitmapSize = 20
)

// cursorMetaSize is the cursor metadata's size with a bitmap of w × h.
func cursorMetaSize(w, h int) int32 { return int32(metaCursorSize + metaBitmapSize + w*h*4) }

// pod builds a POD: a size, a type and a body padded to 8 bytes.
type pod struct{ buf []byte }

func (p *pod) u32(v uint32) { p.buf = binary.LittleEndian.AppendUint32(p.buf, v) }

func (p *pod) pad() {
	for len(p.buf)%8 != 0 {
		p.buf = append(p.buf, 0)
	}
}

// open starts a POD of type t, returning where its size goes.
func (p *pod) open(t uint32) int {
	at := len(p.buf)
	p.u32(0)
	p.u32(t)
	return at
}

// close ends the POD at at, writing its body's size.
func (p *pod) close(at int) {
	binary.LittleEndian.PutUint32(p.buf[at:], uint32(len(p.buf)-at-8))
	p.pad()
}

func (p *pod) id(v uint32) {
	at := p.open(typeID)
	p.u32(v)
	p.close(at)
}

func (p *pod) int(v int32) {
	at := p.open(typeInt)
	p.u32(uint32(v))
	p.close(at)
}

// choice writes a choice of kind among values of type t, each a run of
// 32-bit words of child bytes.
func (p *pod) choice(kind, t, child uint32, values ...uint32) {
	at := p.open(typeChoice)
	p.u32(kind)
	p.u32(0)
	p.u32(child)
	p.u32(t)
	for _, v := range values {
		p.u32(v)
	}
	p.close(at)
}

// array writes an array of values of type t, each 32 bits.
func (p *pod) array(t uint32, values ...uint32) {
	at := p.open(typeArray)
	p.u32(4)
	p.u32(t)
	for _, v := range values {
		p.u32(v)
	}
	p.close(at)
}

// object writes an object of type t for param id, with props written by f.
func (p *pod) object(t, id uint32, f func()) {
	at := p.open(typeObject)
	p.u32(t)
	p.u32(id)
	f()
	p.close(at)
}

// prop starts a property of key; its value follows.
func (p *pod) prop(key uint32) {
	p.u32(key)
	p.u32(0)
}

// enumFormat returns the formats the stream takes: raw video in 4-byte
// pixels of any size and rate. It offers no modifiers, so the compositor
// shares memory rather than DMA-BUFs.
func enumFormat() []byte {
	var p pod
	p.object(objectFormat, paramEnumFormat, func() {
		p.prop(formatMediaType)
		p.id(mediaTypeVideo)
		p.prop(formatMediaSubtype)
		p.id(mediaSubtypeRaw)
		p.prop(formatVideoFormat)
		p.choice(choiceEnum, typeID, 4, FormatBGRx, FormatBGRx, FormatBGRA, FormatRGBx, FormatRGBA)
		p.prop(formatVideoSize)
		p.choice(choiceRange, typeRectangle, 8, 1920, 1080, 1, 1, 16384, 16384)
		p.prop(formatVideoFramerate)
		p.choice(choiceRange, typeFraction, 8, 60, 1, 0, 1, 360, 1)
	})
	return p.buf
}

// AudioRate and AudioChannels are the sound's format, interleaved 32-bit
// floats, which PipeWire converts the output's into.
const (
	AudioRate     = 48000
	AudioChannels = 2
)

// audioFormat returns the one format an audio stream takes.
func audioFormat() []byte {
	var p pod
	p.object(objectFormat, paramEnumFormat, func() {
		p.prop(formatMediaType)
		p.id(mediaTypeAudio)
		p.prop(formatMediaSubtype)
		p.id(mediaSubtypeRaw)
		p.prop(formatAudioFormat)
		p.id(audioF32LE)
		p.prop(formatAudioRate)
		p.int(AudioRate)
		p.prop(formatAudioChannels)
		p.int(AudioChannels)
		p.prop(formatAudioPosition)
		p.array(typeID, channelFL, channelFR)
	})
	return p.buf
}

// bufferParams returns the buffers and metadata the stream asks for once
// its format is set: shared memory, a header and, with cursor, a cursor of
// up to 1024 × 1024.
func bufferParams(cursor bool) [][]byte {
	var buffers, header, cur pod
	buffers.object(objectParamBuffers, paramBuffers, func() {
		buffers.prop(buffersBuffers)
		buffers.choice(choiceRange, typeInt, 4, 4, 2, 16)
		buffers.prop(buffersDataType)
		buffers.choice(choiceFlags, typeInt, 4, 1<<dataMemPtr|1<<dataMemFd)
	})
	header.object(objectParamMeta, paramMeta, func() {
		header.prop(metaType)
		header.id(metaHeader)
		header.prop(metaSize)
		header.int(metaHeaderSize)
	})
	params := [][]byte{buffers.buf, header.buf}
	if cursor {
		cur.object(objectParamMeta, paramMeta, func() {
			cur.prop(metaType)
			cur.id(metaCursor)
			cur.prop(metaSize)
			cur.choice(choiceRange, typeInt, 4,
				uint32(cursorMetaSize(64, 64)), uint32(cursorMetaSize(1, 1)), uint32(cursorMetaSize(1024, 1024)))
		})
		params = append(params, cur.buf)
	}
	return params
}

// Format is a stream's negotiated video format.
type Format struct {
	Format        uint32
	Width, Height int
}

var (
	errPod = errors.New("pipewire: malformed format")
	// ErrStreamLost reports a video stream whose producer tore down its
	// negotiated format without restoring it, as Mutter does when a monitor's
	// mode changes mid-session.
	ErrStreamLost = errors.New("pipewire: the stream producer closed")
)

// parseFormat reads a Format param's video format and size.
func parseFormat(b []byte) (Format, error) {
	var f Format
	if len(b) < 16 {
		return f, errPod
	}
	size := int(binary.LittleEndian.Uint32(b))
	if binary.LittleEndian.Uint32(b[4:]) != typeObject || 8+size > len(b) {
		return f, errPod
	}
	body := b[8 : 8+size]
	if binary.LittleEndian.Uint32(body) != objectFormat {
		return f, errPod
	}
	for p := body[8:]; len(p) >= 16; {
		key := binary.LittleEndian.Uint32(p)
		vsize := int(binary.LittleEndian.Uint32(p[8:]))
		vtype := binary.LittleEndian.Uint32(p[12:])
		end := 16 + (vsize+7)/8*8
		if 16+vsize > len(p) {
			return f, errPod
		}
		v := p[16 : 16+vsize]
		// A choice's first value is its default, the value of a fixed one.
		if vtype == typeChoice && vsize >= 16 {
			vtype = binary.LittleEndian.Uint32(v[12:])
			v = v[16:]
		}
		switch {
		case key == formatVideoFormat && vtype == typeID && len(v) >= 4:
			f.Format = binary.LittleEndian.Uint32(v)
		case key == formatVideoSize && vtype == typeRectangle && len(v) >= 8:
			f.Width = int(binary.LittleEndian.Uint32(v))
			f.Height = int(binary.LittleEndian.Uint32(v[4:]))
		}
		if end > len(p) {
			break
		}
		p = p[end:]
	}
	if f.Format == 0 || f.Width <= 0 || f.Height <= 0 {
		return f, errPod
	}
	return f, nil
}

// Cursor is the cursor metadata of a buffer: whether the cursor is on the
// stream, its hot spot's position in the stream's pixels, and its new
// picture when it changed.
type Cursor struct {
	Visible bool
	X, Y    int
	Bitmap  *Bitmap
}

// Bitmap is a cursor's picture: 4-byte pixels of Format, rows Stride bytes
// apart, and its hot spot. Without pixels the cursor is hidden.
type Bitmap struct {
	Format             uint32
	Width, Height      int
	Stride, HotX, HotY int
	Pixels             []byte
}

// parseCursor reads a buffer's cursor metadata, copying its bitmap.
func parseCursor(m []byte) (Cursor, bool) {
	var c Cursor
	if len(m) < metaCursorSize {
		return c, false
	}
	le := binary.LittleEndian
	if le.Uint32(m) == 0 {
		// An id of 0 is the cursor off the stream.
		return c, true
	}
	c.Visible = true
	c.X, c.Y = int(int32(le.Uint32(m[8:]))), int(int32(le.Uint32(m[12:])))
	hotX, hotY := int(int32(le.Uint32(m[16:]))), int(int32(le.Uint32(m[20:])))
	off := int(le.Uint32(m[24:]))
	if off < metaCursorSize || off+metaBitmapSize > len(m) {
		return c, true
	}
	bm := m[off:]
	b := &Bitmap{
		Format: le.Uint32(bm), Width: int(le.Uint32(bm[4:])), Height: int(le.Uint32(bm[8:])),
		Stride: int(int32(le.Uint32(bm[12:]))), HotX: hotX, HotY: hotY,
	}
	if b.Format == 0 {
		return c, true
	}
	c.Bitmap = b
	pix := int(le.Uint32(bm[16:]))
	if pix < metaBitmapSize || b.Width <= 0 || b.Height <= 0 {
		// A bitmap without pixels hides the cursor.
		b.Width, b.Height = 0, 0
		return c, true
	}
	if b.Stride < b.Width*4 {
		b.Stride = b.Width * 4
	}
	n := (b.Height-1)*b.Stride + b.Width*4
	if pix+n > len(bm) {
		b.Width, b.Height = 0, 0
		return c, true
	}
	b.Pixels = append([]byte(nil), bm[pix:pix+n]...)
	return c, true
}

// Handler hears a stream's pictures, cursor and end, on the stream's own
// thread, one call at a time.
type Handler struct {
	// Frame gets each cycle's newest picture: 4-byte pixels of format,
	// rows stride bytes apart, valid only during the call.
	Frame func(f Format, data []byte, stride int)
	// Cursor gets each buffer's cursor metadata.
	Cursor func(Cursor)
	// End gets why the stream stopped, unless Close stopped it.
	End func(error)
}

// AudioHandler hears an audio stream's sound and end, on the stream's own
// thread, one call at a time.
type AudioHandler struct {
	// Samples gets each buffer's frames, interleaved in AudioChannels,
	// valid only during the call.
	Samples func(pcm []float32)
	// End gets why the stream stopped, unless Close stopped it.
	End func(error)
}
