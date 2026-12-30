package wire

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Heartbeats sets how often each end sends a heartbeat, and how long it
// waits for the other's before ending the session. Timeout also bounds the
// handshake.
type Heartbeats struct{ Interval, Timeout time.Duration }

// DefaultHeartbeats ends a session after about four missed heartbeats. The
// sessions read it as they open; tests shorten it.
var DefaultHeartbeats = Heartbeats{Interval: time.Second, Timeout: 5 * time.Second}

// byeWait bounds how long Close waits to write its Bye on a stalled stream.
const byeWait = time.Second

// Conn is one end of a session after its handshake. Send, SendPicture,
// SendAudio and Close may be called from any goroutine; Receive from one at
// a time.
type Conn struct {
	rwc     io.ReadWriteCloser
	r       *frameReader
	w       *bufio.Writer
	q       *sendQueue
	hb      Heartbeats
	clock   sessionClock
	version uint16

	heard        atomic.Int64 // when the last heartbeat came, on this end's clock
	rtt          atomic.Int64
	rtts         atomic.Uint64
	echoMu       sync.Mutex
	echo, echoAt int64

	statsMu sync.Mutex
	stats   Stats

	closing  atomic.Bool
	failed   atomic.Bool
	done     chan struct{}
	failOnce sync.Once
	err      error
	byeSent  chan struct{}
	workers  sync.WaitGroup
}

// Open runs the handshake on rwc: it sends local, with this build's
// versions, and reads the other end's Hello. On success the Conn owns rwc.
// Two ends without a common version each send a Bye saying why, close rwc
// and return a *VersionError; a Bye in place of a Hello returns a
// *ClosedError.
func Open(rwc io.ReadWriteCloser, local Hello, hb Heartbeats) (*Conn, *Hello, error) {
	local.MinVersion, local.MaxVersion = MinVersion, MaxVersion
	timer := time.AfterFunc(hb.Timeout, func() { rwc.Close() })
	r := newFrameReader(rwc)
	remote, err := exchange(rwc, r, &local)
	if !timer.Stop() {
		return nil, nil, ErrTimeout
	}
	if err != nil {
		rwc.Close()
		return nil, nil, err
	}
	v, ok := version(&local, remote)
	if !ok {
		err := &VersionError{
			Local:  [2]uint16{local.MinVersion, local.MaxVersion},
			Remote: [2]uint16{remote.MinVersion, remote.MaxVersion},
		}
		// The other end sends its own Bye; read it while writing this one,
		// so two ends on an unbuffered pipe never wait on each other.
		timer := time.AfterFunc(byeWait, func() { rwc.Close() })
		exchange(rwc, r, &Bye{Reason: err.Error()})
		timer.Stop()
		rwc.Close()
		return nil, nil, err
	}
	return newConn(rwc, r, hb, v), remote, nil
}

// exchange writes m while it reads the other end's Hello.
func exchange(w io.Writer, r *frameReader, m Message) (*Hello, error) {
	written := make(chan error, 1)
	go func() {
		_, err := w.Write(appendFrames(nil, m.Type(), marshal(m)))
		written <- err
	}()
	remote, err := readHello(r)
	if err != nil {
		return nil, err // the caller closes the stream, ending the write
	}
	return remote, <-written
}

func readHello(r *frameReader) (*Hello, error) {
	t, payload, err := r.next()
	if err != nil {
		return nil, err
	}
	switch t {
	case TypeHello:
		m, err := unmarshal(t, payload)
		if err != nil {
			return nil, errNotHello
		}
		return m.(*Hello), nil
	case TypeBye:
		m, err := unmarshal(t, payload)
		if err != nil {
			return nil, err
		}
		return nil, &ClosedError{Reason: m.(*Bye).Reason}
	}
	return nil, errNotHello
}

// Refuse ends a session before its handshake, sending a Bye with reason in
// place of a Hello, and closes rwc.
func Refuse(rwc io.ReadWriteCloser, reason string) error {
	timer := time.AfterFunc(byeWait, func() { rwc.Close() })
	defer timer.Stop()
	_, err := rwc.Write(appendFrames(nil, TypeBye, marshal(&Bye{Reason: reason})))
	if cerr := rwc.Close(); err == nil {
		err = cerr
	}
	return err
}

// Accept runs the server side of the handshake on rwc: it reads the client's
// Hello, checks for a common protocol version, and calls decide to choose the
// Hello to reply with or an error to refuse the session with. Returning a
// non-nil error from decide sends a Bye with err.Error() in place of a Hello,
// closes rwc, and returns that error.
func Accept(rwc io.ReadWriteCloser, hb Heartbeats, decide func(remote *Hello) (Hello, error)) (*Conn, *Hello, error) {
	timer := time.AfterFunc(hb.Timeout, func() { rwc.Close() })
	r := newFrameReader(rwc)
	remote, err := readHello(r)
	if !timer.Stop() {
		return nil, nil, ErrTimeout
	}
	if err != nil {
		rwc.Close()
		return nil, nil, err
	}
	local := Hello{MinVersion: MinVersion, MaxVersion: MaxVersion}
	v, ok := version(&local, remote)
	if !ok {
		err := &VersionError{
			Local:  [2]uint16{local.MinVersion, local.MaxVersion},
			Remote: [2]uint16{remote.MinVersion, remote.MaxVersion},
		}
		bt := time.AfterFunc(byeWait, func() { rwc.Close() })
		_, _ = rwc.Write(appendFrames(nil, TypeHello, marshal(&local)))
		exchange(rwc, r, &Bye{Reason: err.Error()})
		bt.Stop()
		rwc.Close()
		return nil, nil, err
	}
	reply, err := decide(remote)
	if err != nil {
		Refuse(rwc, err.Error())
		return nil, remote, err
	}
	reply.MinVersion, reply.MaxVersion = MinVersion, MaxVersion
	wtimer := time.AfterFunc(hb.Timeout, func() { rwc.Close() })
	_, err = rwc.Write(appendFrames(nil, TypeHello, marshal(&reply)))
	if !wtimer.Stop() {
		return nil, nil, ErrTimeout
	}
	if err != nil {
		rwc.Close()
		return nil, nil, err
	}
	return newConn(rwc, r, hb, v), remote, nil
}

func newConn(rwc io.ReadWriteCloser, r *frameReader, hb Heartbeats, version uint16) *Conn {
	c := &Conn{
		rwc:     rwc,
		r:       r,
		w:       bufio.NewWriterSize(rwc, 64<<10),
		q:       newSendQueue(),
		hb:      hb,
		clock:   newSessionClock(),
		version: version,
		done:    make(chan struct{}),
		byeSent: make(chan struct{}),
	}
	c.workers.Add(2)
	go c.write()
	go c.beat()
	return c
}

// Version is the protocol version the two ends speak.
func (c *Conn) Version() uint16 { return c.version }

// Clock returns t on this end's session clock, the clock of its heartbeats.
func (c *Conn) Clock(t time.Time) int64 { return c.clock.at(t) }

func (c *Conn) now() int64 { return c.clock.now() }

// RTT is the last measured round trip, or zero before the first.
func (c *Conn) RTT() time.Duration { return time.Duration(c.rtt.Load()) }

// Stats are a connection's counters since it opened: facts about the link
// for whoever adapts to it.
type Stats struct {
	// RTT is the last round trip measured, and RTTs how many were.
	RTT  time.Duration
	RTTs uint64
	// Pictures counts the access units written whole and Dropped those
	// SendPicture dropped instead.
	Pictures, Dropped uint64
	// Delay sums the written units' times from SendPicture to their last
	// byte written, the send queue's backlog as each saw it.
	Delay time.Duration
	// Bytes counts the units' bytes written, a chunk at a time, and Busy the
	// time writing them took, so Bytes over Busy is the stream's pace for
	// pictures, which a stream slower than the units sets.
	Bytes uint64
	Busy  time.Duration
	// AudioDropped counts the sound packets SendAudio dropped from a full
	// lane.
	AudioDropped uint64
}

// Stats returns the connection's counters so far.
func (c *Conn) Stats() Stats {
	c.statsMu.Lock()
	st := c.stats
	c.statsMu.Unlock()
	st.RTT, st.RTTs = c.RTT(), c.rtts.Load()
	return st
}

// PeerClock estimates the other end's session clock now, taking its last
// heartbeat's trip as half the round trip, so it is off by at most half the
// round trip; ok is false before the first round trip.
func (c *Conn) PeerClock() (clock int64, ok bool) {
	rtt := c.rtt.Load()
	c.echoMu.Lock()
	echo, at := c.echo, c.echoAt
	c.echoMu.Unlock()
	if rtt <= 0 || echo == 0 {
		return 0, false
	}
	return echo + c.now() - at + rtt/2, true
}

// Done is closed when the connection ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err returns why the connection ended, or nil while it lasts.
func (c *Conn) Err() error {
	if !c.failed.Load() {
		return nil
	}
	return c.err
}

// fail ends the connection with err, unless it has already ended. Once
// Close began, the other end hanging up on its Bye is ErrClosed too.
func (c *Conn) fail(err error) {
	if c.closing.Load() {
		err = ErrClosed
	}
	c.failOnce.Do(func() {
		c.err = err
		c.failed.Store(true)
		close(c.done)
		c.rwc.Close()
	})
}

// Send queues a control or input message ahead of picture data. It never
// blocks: when the stream has stopped taking them, the connection ends with
// ErrQueueFull.
func (c *Conn) Send(m Message) error {
	if err := c.Err(); err != nil {
		return err
	}
	if err := c.q.push(m); err != nil {
		c.fail(err)
		return err
	}
	return nil
}

// SendBulk queues a clipboard or file message behind input, control and
// pictures, waiting while the bulk lane is full until there is room, the
// connection ends or ctx is done.
func (c *Conn) SendBulk(ctx context.Context, m Message) error {
	if !isBulk(m.Type()) {
		return fmt.Errorf("wire: a message of type %d is not bulk", m.Type())
	}
	for {
		if err := c.Err(); err != nil {
			return err
		}
		wait := c.q.pushBulk(m)
		if wait == nil {
			return nil
		}
		select {
		case <-wait:
		case <-c.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// SendPicture makes au the picture waiting to be written and returns how many
// units it dropped, after which the encoder should send a keyframe.
func (c *Conn) SendPicture(au *AccessUnit) (dropped int) {
	if c.Err() != nil {
		return 1
	}
	dropped = c.q.pushPicture(au, c.now())
	if dropped > 0 {
		c.statsMu.Lock()
		c.stats.Dropped += uint64(dropped)
		c.statsMu.Unlock()
	}
	return dropped
}

// SendAudio queues a sound packet behind control and input and ahead of
// pictures. It never blocks: a lane already full of packets the stream has
// not taken loses its oldest.
func (c *Conn) SendAudio(m *Audio) {
	if c.Err() != nil {
		return
	}
	if c.q.pushAudio(m) > 0 {
		c.statsMu.Lock()
		c.stats.AudioDropped++
		c.statsMu.Unlock()
	}
}

// Receive returns the next message from the other end, handling heartbeats
// itself and skipping types this version does not know. A Bye ends the
// connection with a *ClosedError.
func (c *Conn) Receive() (Message, error) {
	for {
		t, payload, pre, err := c.r.nextMessage()
		if err != nil {
			c.fail(err)
			return nil, c.err
		}
		if pre != nil {
			return pre, nil
		}
		if t == TypeHeartbeat {
			var hb Heartbeat
			d := decoder{b: payload}
			hb.decode(&d)
			if d.short {
				c.fail(fmt.Errorf("wire: a short message of type %d", t))
				return nil, c.err
			}
			c.heartbeat(&hb)
			continue
		}
		m, err := unmarshal(t, payload)
		if err == errUnknownType {
			continue
		}
		if err != nil {
			c.fail(err)
			return nil, c.err
		}
		switch m := m.(type) {
		case *Heartbeat:
			c.heartbeat(m)
			continue
		case *Bye:
			c.fail(&ClosedError{Reason: m.Reason})
			return nil, c.err
		}
		return m, nil
	}
}

func (c *Conn) heartbeat(m *Heartbeat) {
	now := c.now()
	c.heard.Store(now)
	c.echoMu.Lock()
	c.echo, c.echoAt = m.Time, now
	c.echoMu.Unlock()
	if m.Echo != 0 {
		if rtt := now - m.Echo - m.Held; rtt >= 0 {
			c.rtt.Store(rtt)
			c.rtts.Add(1)
		}
	}
}

// Close sends a Bye with reason, waiting a moment for a stalled stream to
// take it, then closes the stream and waits for the connection's workers.
func (c *Conn) Close(reason string) {
	if c.Err() == nil {
		c.closing.Store(true)
		c.q.pushBye(&Bye{Reason: reason})
		timer := time.NewTimer(byeWait)
		select {
		case <-c.byeSent:
		case <-c.done:
		case <-timer.C:
		}
		timer.Stop()
		c.fail(ErrClosed)
	}
	c.workers.Wait()
}

// write sends the queue's messages in its order. A picture and a bulk
// message go a frame at a time, so control and input go between their
// frames, and a bulk frame gets a turn after each picture so pictures never
// starve transfers.
func (c *Conn) write() {
	defer c.workers.Done()
	var (
		msgBuf     []byte
		bulkBuf    []byte
		bulkFD     *FileData
		bulkFDHdr  [headerSize + 4 + binary.MaxVarintLen64]byte
		bulkType   Type
		bulkOff    int
		bulkActive bool

		// Active AccessUnit streamed directly from picAU.Data without copying.
		// picHdr reserves headerSize bytes at the front so the first chunk
		// writes frame header + AccessUnit header in a single call.
		picAU     *AccessUnit
		picHdr    [headerSize + 17 + binary.MaxVarintLen64]byte
		picHdrLen int
		picOff    int

		// queued is when the picture being written was queued.
		queued int64
		// controlled says control was written since the last flush, and
		// bulkTurn that a picture just ended.
		controlled, bulkTurn bool
		fh                   [headerSize]byte
		ctrlBuf              [headerSize + 24]byte
	)
	flush := func() bool {
		if err := c.w.Flush(); err != nil {
			c.fail(err)
			return false
		}
		return true
	}
	writeFrame := func(t byte, payload []byte, doFlush bool) bool {
		fh[0] = t
		binary.BigEndian.PutUint32(fh[1:], uint32(len(payload)))
		if _, err := c.w.Write(fh[:]); err != nil {
			c.fail(err)
			return false
		}
		if len(payload) > 0 {
			if _, err := c.w.Write(payload); err != nil {
				c.fail(err)
				return false
			}
		}
		if doFlush {
			return flush()
		}
		return true
	}
	writeFrames := func(t Type, payload []byte, doFlush bool) bool {
		for len(payload) > chunkSize {
			if !writeFrame(byte(t)|moreFlag, payload[:chunkSize], false) {
				return false
			}
			payload = payload[chunkSize:]
		}
		return writeFrame(byte(t), payload, doFlush)
	}
	writePictureChunk := func() (int, bool, bool) {
		total := picHdrLen + len(picAU.Data)
		rem := total - picOff
		n := min(rem, chunkSize)
		more := rem > chunkSize
		tag := byte(TypeAccessUnit)
		if more {
			tag |= moreFlag
		}
		if picOff == 0 {
			picHdr[0] = tag
			binary.BigEndian.PutUint32(picHdr[1:headerSize], uint32(n))
			hTake := min(n, picHdrLen)
			if _, err := c.w.Write(picHdr[:headerSize+hTake]); err != nil {
				c.fail(err)
				return 0, false, false
			}
			if dTake := n - hTake; dTake > 0 {
				if _, err := c.w.Write(picAU.Data[:dTake]); err != nil {
					c.fail(err)
					return 0, false, false
				}
			}
		} else {
			fh[0] = tag
			binary.BigEndian.PutUint32(fh[1:], uint32(n))
			if _, err := c.w.Write(fh[:]); err != nil {
				c.fail(err)
				return 0, false, false
			}
			if picOff < picHdrLen {
				hTake := min(n, picHdrLen-picOff)
				if _, err := c.w.Write(picHdr[headerSize+picOff : headerSize+picOff+hTake]); err != nil {
					c.fail(err)
					return 0, false, false
				}
				if dTake := n - hTake; dTake > 0 {
					if _, err := c.w.Write(picAU.Data[:dTake]); err != nil {
						c.fail(err)
						return 0, false, false
					}
				}
			} else if n > 0 {
				dOff := picOff - picHdrLen
				if _, err := c.w.Write(picAU.Data[dOff : dOff+n]); err != nil {
					c.fail(err)
					return 0, false, false
				}
			}
		}
		if !flush() {
			return 0, false, false
		}
		picOff += n
		last := !more
		if last {
			picAU = nil
		}
		return headerSize + n, last, true
	}

	const maxRetainBuf = 256 << 10
	for {
		m := c.q.pop(picAU == nil, !bulkActive)
		switch {
		case m != nil && m.Type() == TypeAccessUnit:
			au := m.(*AccessUnit)
			h := picHdr[:headerSize]
			h = binary.BigEndian.AppendUint32(h, au.Width)
			h = binary.BigEndian.AppendUint32(h, au.Height)
			h = binary.BigEndian.AppendUint64(h, uint64(au.Time))
			h = appendBool(h, au.Key)
			h = binary.AppendUvarint(h, uint64(len(au.Data)))
			picHdrLen = len(h) - headerSize
			picAU = au
			picOff = 0
			queued = c.q.poppedAt
		case m != nil && isBulk(m.Type()):
			if fd, ok := m.(*FileData); ok && 4+uvarintLen(uint64(len(fd.Data)))+len(fd.Data) <= chunkSize {
				bulkFD = fd
				bulkActive = true
			} else {
				bulkType = m.Type()
				bulkBuf = m.appendTo(bulkBuf[:0])
				if fd, ok := m.(*FileData); ok && fd.OnWritten != nil {
					fd.OnWritten()
				}
				bulkOff = 0
				bulkActive = true
			}
		case m != nil:
			// Fast path for hot fixed-size control messages and single-chunk Audio:
			// encode directly into stack ctrlBuf without touching msgBuf.
			switch msg := m.(type) {
			case *Audio:
				hdrLen := 8 + uvarintLen(uint64(len(msg.Data)))
				payloadLen := hdrLen + len(msg.Data)
				if payloadLen <= chunkSize {
					h := ctrlBuf[:headerSize]
					h[0] = byte(TypeAudio)
					binary.BigEndian.PutUint32(h[1:headerSize], uint32(payloadLen))
					h = binary.BigEndian.AppendUint64(h, uint64(msg.Time))
					h = binary.AppendUvarint(h, uint64(len(msg.Data)))
					if _, err := c.w.Write(h); err != nil {
						c.fail(err)
						return
					}
					if len(msg.Data) > 0 {
						if _, err := c.w.Write(msg.Data); err != nil {
							c.fail(err)
							return
						}
					}
					controlled = true
					continue
				}
			case *Pointer:
				ctrlBuf[0] = byte(TypePointer)
				binary.BigEndian.PutUint32(ctrlBuf[1:5], 9)
				binary.BigEndian.PutUint32(ctrlBuf[5:9], uint32(msg.X))
				binary.BigEndian.PutUint32(ctrlBuf[9:13], uint32(msg.Y))
				ctrlBuf[13] = byte(msg.Buttons)
				if _, err := c.w.Write(ctrlBuf[:14]); err != nil {
					c.fail(err)
					return
				}
				controlled = true
				continue
			case *PointerDelta:
				ctrlBuf[0] = byte(TypePointerDelta)
				binary.BigEndian.PutUint32(ctrlBuf[1:5], 9)
				binary.BigEndian.PutUint32(ctrlBuf[5:9], uint32(msg.DX))
				binary.BigEndian.PutUint32(ctrlBuf[9:13], uint32(msg.DY))
				ctrlBuf[13] = byte(msg.Buttons)
				if _, err := c.w.Write(ctrlBuf[:14]); err != nil {
					c.fail(err)
					return
				}
				controlled = true
				continue
			case *CursorPosition:
				ctrlBuf[0] = byte(TypeCursorPosition)
				binary.BigEndian.PutUint32(ctrlBuf[1:5], 9)
				binary.BigEndian.PutUint32(ctrlBuf[5:9], uint32(msg.X))
				binary.BigEndian.PutUint32(ctrlBuf[9:13], uint32(msg.Y))
				if msg.Visible {
					ctrlBuf[13] = 1
				} else {
					ctrlBuf[13] = 0
				}
				if _, err := c.w.Write(ctrlBuf[:14]); err != nil {
					c.fail(err)
					return
				}
				controlled = true
				continue
			case *Key:
				ctrlBuf[0] = byte(TypeKey)
				binary.BigEndian.PutUint32(ctrlBuf[1:5], 3)
				binary.BigEndian.PutUint16(ctrlBuf[5:7], msg.Usage)
				if msg.Down {
					ctrlBuf[7] = 1
				} else {
					ctrlBuf[7] = 0
				}
				if _, err := c.w.Write(ctrlBuf[:8]); err != nil {
					c.fail(err)
					return
				}
				controlled = true
				continue
			case *Wheel:
				ctrlBuf[0] = byte(TypeWheel)
				binary.BigEndian.PutUint32(ctrlBuf[1:5], 8)
				binary.BigEndian.PutUint32(ctrlBuf[5:9], uint32(msg.DX))
				binary.BigEndian.PutUint32(ctrlBuf[9:13], uint32(msg.DY))
				if _, err := c.w.Write(ctrlBuf[:13]); err != nil {
					c.fail(err)
					return
				}
				controlled = true
				continue
			case *Heartbeat:
				ctrlBuf[0] = byte(TypeHeartbeat)
				binary.BigEndian.PutUint32(ctrlBuf[1:5], 24)
				binary.BigEndian.PutUint64(ctrlBuf[5:13], uint64(msg.Time))
				binary.BigEndian.PutUint64(ctrlBuf[13:21], uint64(msg.Echo))
				binary.BigEndian.PutUint64(ctrlBuf[21:29], uint64(msg.Held))
				if _, err := c.w.Write(ctrlBuf[:29]); err != nil {
					c.fail(err)
					return
				}
				controlled = true
				continue
			case *KeyframeRequest:
				ctrlBuf[0] = byte(TypeKeyframeRequest)
				binary.BigEndian.PutUint32(ctrlBuf[1:5], 0)
				if _, err := c.w.Write(ctrlBuf[:5]); err != nil {
					c.fail(err)
					return
				}
				controlled = true
				continue
			case *SAS:
				ctrlBuf[0] = byte(TypeSAS)
				binary.BigEndian.PutUint32(ctrlBuf[1:5], 0)
				if _, err := c.w.Write(ctrlBuf[:5]); err != nil {
					c.fail(err)
					return
				}
				controlled = true
				continue
			}
			if cap(msgBuf) < headerSize {
				msgBuf = make([]byte, headerSize, 256)
			} else {
				msgBuf = msgBuf[:headerSize]
			}
			msgBuf = m.appendTo(msgBuf)
			_, bye := m.(*Bye)
			payloadLen := len(msgBuf) - headerSize
			if payloadLen <= chunkSize {
				msgBuf[0] = byte(m.Type())
				binary.BigEndian.PutUint32(msgBuf[1:headerSize], uint32(payloadLen))
				if _, err := c.w.Write(msgBuf); err != nil {
					c.fail(err)
					return
				}
				if bye && !flush() {
					return
				}
			} else if !writeFrames(m.Type(), msgBuf[headerSize:], bye) {
				return
			}
			if cap(msgBuf) > maxRetainBuf {
				msgBuf = nil
			}
			if bye {
				close(c.byeSent)
				return
			}
			controlled = true
		case picAU != nil && (!bulkActive || !bulkTurn):
			start := c.now()
			writtenBytes, last, ok := writePictureChunk()
			if !ok {
				return
			}
			controlled, bulkTurn = false, last
			c.written(writtenBytes, start, queued, last)
		case bulkActive:
			// Control waiting in the buffer goes now, not after the bulk.
			if controlled && !flush() {
				return
			}
			if bulkFD != nil {
				h := bulkFDHdr[:headerSize]
				h = binary.BigEndian.AppendUint32(h, bulkFD.ID)
				h = binary.AppendUvarint(h, uint64(len(bulkFD.Data)))
				h[0] = byte(TypeFileData)
				binary.BigEndian.PutUint32(h[1:headerSize], uint32(len(h)-headerSize+len(bulkFD.Data)))
				if _, err := c.w.Write(h); err != nil {
					c.fail(err)
					return
				}
				if len(bulkFD.Data) > 0 {
					if _, err := c.w.Write(bulkFD.Data); err != nil {
						c.fail(err)
						return
					}
				}
				onWritten := bulkFD.OnWritten
				bulkFD = nil
				bulkActive = false
				if onWritten != nil {
					onWritten()
				}
			} else {
				rem := len(bulkBuf) - bulkOff
				n := min(rem, chunkSize)
				t := byte(bulkType)
				if rem > chunkSize {
					t |= moreFlag
				}
				if !writeFrame(t, bulkBuf[bulkOff:bulkOff+n], false) {
					return
				}
				bulkOff += n
				if bulkOff >= len(bulkBuf) {
					bulkActive = false
					if cap(bulkBuf) > maxRetainBuf {
						bulkBuf = nil
					}
				}
			}
			controlled, bulkTurn = false, false
		default:
			if !flush() {
				return
			}
			controlled = false
			select {
			case <-c.q.wake:
			case <-c.done:
				return
			}
		}
	}
}

// written counts n bytes of a picture written from start, on the session
// clock, and the picture queued at queued when last says they ended it.
func (c *Conn) written(n int, start, queued int64, last bool) {
	now := c.now()
	c.statsMu.Lock()
	c.stats.Bytes += uint64(n)
	c.stats.Busy += time.Duration(now - start)
	if last {
		c.stats.Pictures++
		c.stats.Delay += time.Duration(now - queued)
	}
	c.statsMu.Unlock()
}

// beat sends heartbeats and ends the connection when the other end's stop.
func (c *Conn) beat() {
	defer c.workers.Done()
	ticker := time.NewTicker(c.hb.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
		}
		now := c.now()
		if time.Duration(now-c.heard.Load()) > c.hb.Timeout {
			c.fail(ErrTimeout)
			return
		}
		m := &Heartbeat{Time: now}
		c.echoMu.Lock()
		if c.echo != 0 {
			m.Echo, m.Held = c.echo, now-c.echoAt
		}
		c.echoMu.Unlock()
		c.Send(m)
	}
}
