package wire

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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

// frameReader reads frames and joins the chunks of each message.
type frameReader struct {
	r       *bufio.Reader
	header  [headerSize]byte
	partial map[Type][]byte
}

func newFrameReader(r io.Reader) *frameReader {
	return &frameReader{r: bufio.NewReaderSize(r, 64<<10), partial: map[Type][]byte{}}
}

// next returns the next whole message's type and payload.
func (r *frameReader) next() (Type, []byte, error) {
	for {
		if _, err := io.ReadFull(r.r, r.header[:]); err != nil {
			return 0, nil, err
		}
		t := Type(r.header[0] &^ moreFlag)
		more := r.header[0]&moreFlag != 0
		n := binary.BigEndian.Uint32(r.header[1:])
		if n > maxFrame {
			return 0, nil, fmt.Errorf("%w: a frame of %d bytes", errTooLarge, n)
		}
		prev := r.partial[t]
		if len(prev)+int(n) > maxMessage {
			return 0, nil, fmt.Errorf("%w: a message over %d bytes", errTooLarge, maxMessage)
		}
		payload := append(prev, make([]byte, n)...)
		if _, err := io.ReadFull(r.r, payload[len(prev):]); err != nil {
			return 0, nil, noEOF(err)
		}
		if more {
			r.partial[t] = payload
			continue
		}
		delete(r.partial, t)
		return t, payload, nil
	}
}

// noEOF turns an EOF inside a frame into io.ErrUnexpectedEOF.
func noEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
