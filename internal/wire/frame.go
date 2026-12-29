package wire

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
)

// A frame is a header of a type byte and a big-endian uint32 length, then
// that many bytes of payload. The type's high bit says more frames of the
// type follow with the rest of the message, so a large message goes out in
// chunks other types can come between.
const (
	headerSize = 5
	moreFlag   = 0x80

	// chunkSize bounds what a frame carries when it is written, so a click
	// waits at most for one chunk of a picture.
	chunkSize = 16 << 10
	// maxFrame and maxMessage bound what a reader allocates for a peer.
	maxFrame   = 1 << 20
	maxMessage = 64 << 20
)

// errTooLarge reports a frame or message beyond what a reader accepts.
var errTooLarge = errors.New("wire: message too large")

// appendFrames appends payload to b as frames of type t, in chunks.
func appendFrames(b []byte, t Type, payload []byte) []byte {
	chunks := 1
	if len(payload) > chunkSize {
		chunks = (len(payload) + chunkSize - 1) / chunkSize
	}
	b = slices.Grow(b, len(payload)+chunks*headerSize)
	for len(payload) > chunkSize {
		b = appendFrame(b, byte(t)|moreFlag, payload[:chunkSize])
		payload = payload[chunkSize:]
	}
	return appendFrame(b, byte(t), payload)
}

func appendFrame(b []byte, t byte, payload []byte) []byte {
	b = append(b, t)
	b = binary.BigEndian.AppendUint32(b, uint32(len(payload)))
	return append(b, payload...)
}

// aliasesPayload reports whether unmarshal for type t keeps a sub-slice of
// payload in the returned Message rather than copying out of it.
func aliasesPayload(t Type) bool {
	switch t {
	case TypeAccessUnit, TypeAudio, TypeCursorShape, TypeClipboard, TypeFileData:
		return true
	}
	return false
}

// chunkHint estimates the full payload length from a multi-chunk message's
// first chunk so reassembly allocates once instead of doubling.
func chunkHint(t Type, first []byte, n int) int {
	const maxHint = 2 << 20
	if t == TypeClipboard {
		textLen, k1 := binary.Uvarint(first)
		if k1 > 0 && textLen <= uint64(len(first)-k1) {
			pngOff := k1 + int(textLen)
			if pngOff < len(first) {
				if pngLen, k2 := binary.Uvarint(first[pngOff:]); k2 > 0 && pngLen <= uint64(maxHint-pngOff-k2-1) {
					if exact := pngOff + k2 + int(pngLen) + 1; exact >= n {
						return exact
					}
				}
			}
		}
		return min(max(n*2, chunkSize*2), maxMessage)
	}
	var off int
	switch t {
	case TypeAccessUnit:
		off = 17
	case TypeCursorShape:
		off = 16
	case TypeFileData:
		off = 4
	default:
		return min(max(n*2, chunkSize*2), maxMessage)
	}
	if len(first) > off {
		if dlen, k := binary.Uvarint(first[off:]); k > 0 && dlen <= uint64(maxHint-off-k) {
			if exact := off + k + int(dlen); exact >= n {
				return exact
			}
		}
	}
	return min(max(n*2, chunkSize*2), maxMessage)
}

func readFull(r *bufio.Reader, dst []byte) error {
	if len(dst) == 0 {
		return nil
	}
	n, err := r.Read(dst)
	if n == len(dst) {
		return nil
	}
	if err != nil {
		if n > 0 && err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	_, err = io.ReadFull(r, dst[n:])
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

type partialEntry struct {
	t   Type
	buf []byte
}

// frameReader reads frames and joins the chunks of each message.
type frameReader struct {
	r               *bufio.Reader
	header          [headerSize]byte
	scratch         [256]byte
	partial         [4]partialEntry
	partialN        int
	partialOverflow map[Type][]byte
}

func newFrameReader(r io.Reader) *frameReader {
	return &frameReader{r: bufio.NewReaderSize(r, 64<<10)}
}

func (r *frameReader) getPartial(t Type) ([]byte, int) {
	for i := range r.partialN {
		if r.partial[i].t == t {
			return r.partial[i].buf, i
		}
	}
	if r.partialOverflow != nil {
		if buf, ok := r.partialOverflow[t]; ok {
			return buf, -2
		}
	}
	return nil, -1
}

func (r *frameReader) setPartial(t Type, buf []byte, idx int) {
	if idx >= 0 {
		r.partial[idx].buf = buf
		return
	}
	if idx == -2 {
		r.partialOverflow[t] = buf
		return
	}
	if r.partialN < len(r.partial) {
		r.partial[r.partialN] = partialEntry{t: t, buf: buf}
		r.partialN++
		return
	}
	if r.partialOverflow == nil {
		r.partialOverflow = make(map[Type][]byte, 4)
	}
	r.partialOverflow[t] = buf
}

func (r *frameReader) delPartial(t Type, idx int) {
	if idx >= 0 {
		last := r.partialN - 1
		if idx != last {
			r.partial[idx] = r.partial[last]
		}
		r.partial[last] = partialEntry{}
		r.partialN = last
		return
	}
	delete(r.partialOverflow, t)
}

// next returns the next whole message's type and payload.
func (r *frameReader) next() (Type, []byte, error) {
	t, payload, _, err := r.nextCore(false)
	return t, payload, err
}

// nextMessage returns either a pre-decoded pooled message (for single-chunk
// FileData) or the next whole message's type and payload.
func (r *frameReader) nextMessage() (Type, []byte, Message, error) {
	return r.nextCore(true)
}

func (r *frameReader) readPooledFileData(n int) (*FileData, error) {
	prefixLen := min(n, 4+binary.MaxVarintLen64)
	var pfx []byte
	if p, err := r.r.Peek(prefixLen); err == nil {
		pfx = p
	} else {
		if err := readFull(r.r, r.scratch[:prefixLen]); err != nil {
			return nil, noEOF(err)
		}
		pfx = r.scratch[:prefixLen]
	}
	id := binary.BigEndian.Uint32(pfx[:4])
	dlen, k := binary.Uvarint(pfx[4:prefixLen])
	hdrLen := 4 + k
	if k <= 0 || dlen > uint64(n-hdrLen) {
		return nil, fmt.Errorf("wire: a short message of type %d", TypeFileData)
	}
	fd := fileDataPool.Get().(*FileData)
	fd.ID = id
	fd.Data = fd.Data[:int(dlen)]
	if &pfx[0] != &r.scratch[0] {
		_, _ = r.r.Discard(hdrLen)
		if err := readFull(r.r, fd.Data); err != nil {
			ReleaseFileData(fd)
			return nil, noEOF(err)
		}
		if trailing := n - hdrLen - int(dlen); trailing > 0 {
			if _, err := io.CopyN(io.Discard, r.r, int64(trailing)); err != nil {
				ReleaseFileData(fd)
				return nil, noEOF(err)
			}
		}
		return fd, nil
	}
	already := min(prefixLen-hdrLen, int(dlen))
	if already > 0 {
		copy(fd.Data[:already], r.scratch[hdrLen:hdrLen+already])
	}
	if already < int(dlen) {
		if err := readFull(r.r, fd.Data[already:]); err != nil {
			ReleaseFileData(fd)
			return nil, noEOF(err)
		}
	}
	if trailing := n - max(prefixLen, hdrLen+int(dlen)); trailing > 0 {
		if _, err := io.CopyN(io.Discard, r.r, int64(trailing)); err != nil {
			ReleaseFileData(fd)
			return nil, noEOF(err)
		}
	}
	return fd, nil
}

func (r *frameReader) nextCore(poolFileData bool) (Type, []byte, Message, error) {
	for {
		var t Type
		var more bool
		var n uint32
		if avail := r.r.Buffered(); avail >= headerSize {
			hdr, _ := r.r.Peek(headerSize)
			t = Type(hdr[0] &^ moreFlag)
			more = hdr[0]&moreFlag != 0
			n = binary.BigEndian.Uint32(hdr[1:])
			if !more && n <= maxFrame && r.partialN == 0 && len(r.partialOverflow) == 0 && !aliasesPayload(t) {
				if n == 0 {
					_, _ = r.r.Discard(headerSize)
					return t, r.scratch[:0], nil, nil
				}
				if avail >= headerSize+int(n) {
					buf, _ := r.r.Peek(headerSize + int(n))
					_, _ = r.r.Discard(headerSize + int(n))
					return t, buf[headerSize:], nil, nil
				}
			}
			_, _ = r.r.Discard(headerSize)
		} else {
			if err := readFull(r.r, r.header[:]); err != nil {
				return 0, nil, nil, err
			}
			t = Type(r.header[0] &^ moreFlag)
			more = r.header[0]&moreFlag != 0
			n = binary.BigEndian.Uint32(r.header[1:])
		}
		if n > maxFrame {
			return 0, nil, nil, fmt.Errorf("%w: a frame of %d bytes", errTooLarge, n)
		}
		var prev []byte
		idx := -1
		if r.partialN > 0 || len(r.partialOverflow) > 0 {
			prev, idx = r.getPartial(t)
		}
		if prev == nil {
			if !more {
				if n == 0 {
					return t, r.scratch[:0], nil, nil
				}
				if poolFileData && t == TypeFileData && n >= 5 && n <= chunkSize {
					fd, err := r.readPooledFileData(int(n))
					if err != nil {
						return 0, nil, nil, err
					}
					return t, nil, fd, nil
				}
				if !aliasesPayload(t) {
					if r.r.Buffered() >= int(n) {
						payload, _ := r.r.Peek(int(n))
						_, _ = r.r.Discard(int(n))
						return t, payload, nil, nil
					}
					var payload []byte
					if int(n) <= len(r.scratch) {
						payload = r.scratch[:n]
					} else {
						payload = make([]byte, n)
					}
					if err := readFull(r.r, payload); err != nil {
						return 0, nil, nil, noEOF(err)
					}
					return t, payload, nil, nil
				}
				payload := make([]byte, n)
				if err := readFull(r.r, payload); err != nil {
					return 0, nil, nil, noEOF(err)
				}
				return t, payload, nil, nil
			}
			var capHint int
			switch t {
			case TypeAccessUnit, TypeCursorShape, TypeFileData, TypeClipboard:
				peekLimit := 28
				if t == TypeClipboard {
					peekLimit = 64
				}
				peekN := min(int(n), peekLimit)
				if pfx, err := r.r.Peek(peekN); err == nil {
					capHint = chunkHint(t, pfx, int(n))
				} else {
					capHint = min(max(int(n)*2, chunkSize*2), maxMessage)
				}
			default:
				capHint = min(max(int(n)*2, chunkSize*2), maxMessage)
			}
			payload := make([]byte, n, capHint)
			if err := readFull(r.r, payload); err != nil {
				return 0, nil, nil, noEOF(err)
			}
			r.setPartial(t, payload, -1)
			continue
		}
		off := len(prev)
		need := off + int(n)
		if need > maxMessage {
			return 0, nil, nil, fmt.Errorf("%w: a message over %d bytes", errTooLarge, maxMessage)
		}
		if cap(prev) < need {
			newCap := min(max(need, cap(prev)*2), maxMessage)
			buf := make([]byte, need, newCap)
			copy(buf, prev)
			prev = buf
		} else {
			prev = prev[:need]
		}
		if err := readFull(r.r, prev[off:]); err != nil {
			return 0, nil, nil, noEOF(err)
		}
		if more {
			r.setPartial(t, prev, idx)
			continue
		}
		r.delPartial(t, idx)
		return t, prev, nil, nil
	}
}

// noEOF turns an EOF inside a frame into io.ErrUnexpectedEOF.
func noEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
