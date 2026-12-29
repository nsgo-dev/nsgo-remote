package rfb

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// Frame is a BGRA snapshot of the remote RFB framebuffer. Call Done once
// Data is no longer read so the client can recycle its backing storage.
type Frame struct {
	Width  int
	Height int
	Stride int
	Data   []byte
	At     time.Time
	client *Client
}

// Done returns the frame's pixel buffer to the client's pool when it was
// created by a Client. Extra calls are a no-op.
func (f *Frame) Done() {
	if f != nil && f.client != nil {
		c, b := f.client, f.Data
		f.client = nil
		if b != nil {
			c.releaseFrameBuf(b)
		}
	}
}

const (
	// minUpdateInterval paces incremental FramebufferUpdateRequests (~30 fps)
	// so locked-screen loopback polling stays light.
	minUpdateInterval = 33 * time.Millisecond

	msgFramebufferUpdate   = 0
	msgSetColourMapEntries = 1
	msgBell                = 2
	msgServerCutText       = 3

	clientSetPixelFormat        = 0
	clientSetEncodings          = 2
	clientFramebufferReq        = 3
	clientKeyEvent              = 4
	clientPointerEvent          = 5
	hidLeftShift         uint16 = 0xE1
	hidRightShift        uint16 = 0xE5
)

// Client is a connected RFB 3.8 client.
type Client struct {
	conn     net.Conn
	writeMu  sync.Mutex
	writeBuf [256]byte

	mu          sync.Mutex
	fbW, fbH    int
	latestFrame *Frame
	framePool   [][]byte
	frameReady  chan struct{}
	pendingCur  bool
	curShape    *server.CursorShape
	curX, curY  int
	curVis      bool
	curReady    chan struct{}
	readErr     error
	closed      bool
	stopCh      chan struct{}

	// Input state protected by inputMu.
	inputMu     sync.Mutex
	shiftLeft   bool
	shiftRight  bool
	pressedSyms map[uint16]uint32
	ptrX, ptrY  int
	ptrButtons  byte
	wheelX      int
	wheelY      int

	done chan struct{}
}

// Dial connects to addr (for example "127.0.0.1:5900"), runs the RFB 3.8
// handshake (compatible with macOS screensharingd's 003.889 banner), sets 32bpp
// BGRA pixel format and encodings, and starts reading updates.
func Dial(ctx context.Context, addr string, auth AuthFunc) (*Client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c, err := DialConn(ctx, conn, auth)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

// DialConn runs the RFB 3.8 handshake on an already-opened connection and owns
// conn once it returns nil error.
func DialConn(ctx context.Context, conn net.Conn, auth AuthFunc) (*Client, error) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	br := bufio.NewReaderSize(conn, 64<<10)

	// 1. ProtocolVersion handshake.
	var banner [12]byte
	if _, err := io.ReadFull(br, banner[:]); err != nil {
		return nil, fmt.Errorf("rfb: reading protocol version: %w", err)
	}
	if err := validateVersionBanner(string(banner[:])); err != nil {
		return nil, err
	}
	if _, err := conn.Write([]byte("RFB 003.008\n")); err != nil {
		return nil, fmt.Errorf("rfb: writing protocol version: %w", err)
	}

	// 2. Security negotiation.
	rw := struct {
		io.Reader
		io.Writer
	}{br, conn}
	if err := negotiateSecurity(ctx, rw, auth); err != nil {
		return nil, err
	}

	// 3. ClientInit (shared = 1).
	if _, err := conn.Write([]byte{1}); err != nil {
		return nil, fmt.Errorf("rfb: writing ClientInit: %w", err)
	}

	// 4. ServerInit.
	var initHdr [24]byte
	if _, err := io.ReadFull(br, initHdr[:]); err != nil {
		return nil, fmt.Errorf("rfb: reading ServerInit: %w", err)
	}
	w := int(binary.BigEndian.Uint16(initHdr[0:2]))
	h := int(binary.BigEndian.Uint16(initHdr[2:4]))
	nameLen := binary.BigEndian.Uint32(initHdr[20:24])
	if nameLen > 0 {
		if _, err := io.CopyN(io.Discard, br, int64(nameLen)); err != nil {
			return nil, fmt.Errorf("rfb: reading desktop name: %w", err)
		}
	}

	// Clear handshake deadline once established.
	_ = conn.SetDeadline(time.Time{})

	c := &Client{
		conn:        conn,
		fbW:         w,
		fbH:         h,
		frameReady:  make(chan struct{}, 1),
		curReady:    make(chan struct{}, 1),
		stopCh:      make(chan struct{}),
		pressedSyms: map[uint16]uint32{},
		done:        make(chan struct{}),
	}

	// 5. Configure 32bpp little-endian BGRA pixel format & encodings.
	if err := c.sendSetPixelFormat(); err != nil {
		return nil, err
	}
	if err := c.sendSetEncodings(); err != nil {
		return nil, err
	}
	if w > 0 && h > 0 {
		if err := c.requestUpdate(false, w, h); err != nil {
			return nil, err
		}
	}

	fb := newFramebuffer(w, h)
	go c.readLoop(br, fb)
	return c, nil
}

func validateVersionBanner(s string) error {
	if !strings.HasPrefix(s, "RFB ") || len(s) != 12 || s[7] != '.' || s[11] != '\n' {
		return fmt.Errorf("rfb: unexpected server banner %q", s)
	}
	major, err1 := strconv.Atoi(s[4:7])
	minor, err2 := strconv.Atoi(s[8:11])
	if err1 != nil || err2 != nil || major != 3 || minor < 3 {
		return fmt.Errorf("rfb: unsupported server version %q", strings.TrimSpace(s))
	}
	return nil
}

func (c *Client) sendSetPixelFormat() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	msg := c.writeBuf[:20]
	clear(msg)
	msg[0] = clientSetPixelFormat
	// 32bpp, depth 24, little-endian, true-color, BGRA (R<<16 | G<<8 | B<<0).
	msg[4] = 32 // bits-per-pixel
	msg[5] = 24 // depth
	msg[6] = 0  // big-endian-flag = 0 (little-endian)
	msg[7] = 1  // true-colour-flag = 1
	binary.BigEndian.PutUint16(msg[8:10], 255)
	binary.BigEndian.PutUint16(msg[10:12], 255)
	binary.BigEndian.PutUint16(msg[12:14], 255)
	msg[14] = 16 // red-shift
	msg[15] = 8  // green-shift
	msg[16] = 0  // blue-shift
	_, err := c.conn.Write(msg)
	return err
}

func (c *Client) sendSetEncodings() error {
	encs := [...]int32{
		EncodingZRLE,
		EncodingZlib,
		EncodingCopyRect,
		EncodingRaw,
		EncodingDesktopSize,
		EncodingCursor,
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	msg := c.writeBuf[:4+4*len(encs)]
	msg[0], msg[1] = clientSetEncodings, 0
	binary.BigEndian.PutUint16(msg[2:4], uint16(len(encs)))
	for i, e := range encs {
		binary.BigEndian.PutUint32(msg[4+i*4:], uint32(e))
	}
	_, err := c.conn.Write(msg)
	return err
}

func (c *Client) requestUpdate(incremental bool, w, h int) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	msg := c.writeBuf[:10]
	msg[0] = clientFramebufferReq
	if incremental {
		msg[1] = 1
	} else {
		msg[1] = 0
	}
	msg[2], msg[3], msg[4], msg[5] = 0, 0, 0, 0
	binary.BigEndian.PutUint16(msg[6:8], uint16(w))
	binary.BigEndian.PutUint16(msg[8:10], uint16(h))
	_, err := c.conn.Write(msg)
	return err
}

func (c *Client) readLoop(br *bufio.Reader, fb *framebuffer) {
	defer func() {
		fb.close()
		close(c.done)
	}()

	var lastReq time.Time
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		msgType, err := br.ReadByte()
		if err != nil {
			c.setReadErr(err)
			return
		}
		switch msgType {
		case msgFramebufferUpdate:
			var hdr [3]byte
			if _, err := io.ReadFull(br, hdr[:]); err != nil {
				c.setReadErr(err)
				return
			}
			numRects := int(binary.BigEndian.Uint16(hdr[1:3]))
			anyDirty := false
			anyResized := false
			for range numRects {
				dirty, resized, curShape, err := fb.decodeRect(br)
				if err != nil {
					c.setReadErr(err)
					return
				}
				if dirty {
					anyDirty = true
				}
				if resized {
					anyResized = true
				}
				if curShape != nil {
					c.pushCursorShape(curShape)
				}
			}
			if anyDirty && fb.width > 0 && fb.height > 0 {
				c.pushFrame(fb)
			}
			if fb.width > 0 && fb.height > 0 {
				if wait := minUpdateInterval - time.Since(lastReq); !anyResized && wait > 0 {
					if timer == nil {
						timer = time.NewTimer(wait)
					} else {
						timer.Reset(wait)
					}
					select {
					case <-timer.C:
					case <-c.stopCh:
						return
					}
				}
				lastReq = time.Now()
				if err := c.requestUpdate(!anyResized, fb.width, fb.height); err != nil {
					c.setReadErr(err)
					return
				}
			}

		case msgSetColourMapEntries:
			var hdr [5]byte
			if _, err := io.ReadFull(br, hdr[:]); err != nil {
				c.setReadErr(err)
				return
			}
			n := int(binary.BigEndian.Uint16(hdr[3:5]))
			if _, err := io.CopyN(io.Discard, br, int64(n)*6); err != nil {
				c.setReadErr(err)
				return
			}

		case msgBell:
			// Ignore server bell.

		case msgServerCutText:
			var hdr [7]byte
			if _, err := io.ReadFull(br, hdr[:]); err != nil {
				c.setReadErr(err)
				return
			}
			n := binary.BigEndian.Uint32(hdr[3:7])
			if _, err := io.CopyN(io.Discard, br, int64(n)); err != nil {
				c.setReadErr(err)
				return
			}

		default:
			c.setReadErr(fmt.Errorf("rfb: unknown server message type %d", msgType))
			return
		}
	}
}

func (c *Client) setReadErr(err error) {
	c.mu.Lock()
	if c.readErr == nil {
		c.readErr = err
	}
	c.mu.Unlock()
	select {
	case c.frameReady <- struct{}{}:
	default:
	}
	select {
	case c.curReady <- struct{}{}:
	default:
	}
}

func (c *Client) acquireFrameBuf(size int) []byte {
	c.mu.Lock()
	for len(c.framePool) > 0 {
		last := len(c.framePool) - 1
		b := c.framePool[last]
		c.framePool[last] = nil
		c.framePool = c.framePool[:last]
		if len(b) == size {
			c.mu.Unlock()
			return b
		}
	}
	c.mu.Unlock()
	return make([]byte, size)
}

func (c *Client) releaseFrameBuf(b []byte) {
	c.mu.Lock()
	if !c.closed && len(c.framePool) < 3 {
		c.framePool = append(c.framePool, b)
	}
	c.mu.Unlock()
}

func (c *Client) pushFrame(fb *framebuffer) {
	// Align to even pixel dimensions so downstream H.264/NV12 encoders accept
	// every framebuffer size.
	w, h := fb.width&^1, fb.height&^1
	if w <= 0 || h <= 0 {
		return
	}
	stride := w * 4
	data := c.acquireFrameBuf(stride * h)
	srcStride := fb.width * 4
	if stride == srcStride {
		copy(data, fb.pix[:h*stride])
	} else {
		for y := range h {
			copy(data[y*stride:(y+1)*stride], fb.pix[y*srcStride:y*srcStride+stride])
		}
	}
	f := &Frame{
		Width:  w,
		Height: h,
		Stride: stride,
		Data:   data,
		At:     time.Now(),
		client: c,
	}

	c.mu.Lock()
	c.fbW, c.fbH = fb.width, fb.height
	old := c.latestFrame
	c.latestFrame = f
	c.mu.Unlock()
	if old != nil {
		old.Done()
	}
	select {
	case c.frameReady <- struct{}{}:
	default:
	}
}

func (c *Client) pushCursorShape(shape *server.CursorShape) {
	c.inputMu.Lock()
	x, y := c.ptrX, c.ptrY
	c.inputMu.Unlock()

	visible := shape.Width > 0 && shape.Height > 0
	var s *server.CursorShape
	if visible {
		s = shape
	}

	c.mu.Lock()
	c.curShape = s
	c.curX, c.curY, c.curVis = x, y, visible
	c.pendingCur = true
	c.mu.Unlock()
	select {
	case c.curReady <- struct{}{}:
	default:
	}
}

func (c *Client) pushCursorPos(x, y int) {
	c.mu.Lock()
	if c.curX == x && c.curY == y && c.curVis {
		c.mu.Unlock()
		return
	}
	c.curX, c.curY, c.curVis = x, y, true
	c.pendingCur = true
	c.mu.Unlock()
	select {
	case c.curReady <- struct{}{}:
	default:
	}
}

// NextFrame returns the newest framebuffer snapshot or waits until one arrives,
// the connection closes, or ctx is done.
func (c *Client) NextFrame(ctx context.Context) (*Frame, error) {
	for {
		c.mu.Lock()
		f := c.latestFrame
		c.latestFrame = nil
		err := c.readErr
		c.mu.Unlock()
		if f != nil {
			return f, nil
		}
		if err != nil {
			return nil, err
		}
		select {
		case <-c.frameReady:
		case <-c.done:
			c.mu.Lock()
			err = c.readErr
			c.mu.Unlock()
			if err == nil {
				err = io.EOF
			}
			return nil, err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// NextCursor returns the next RFB cursor update or waits until one arrives,
// stopCh closes, the connection closes, or ctx is done.
func (c *Client) NextCursor(ctx context.Context, stopCh <-chan struct{}) (server.CursorState, bool, error) {
	for {
		c.mu.Lock()
		if c.pendingCur {
			st := server.CursorState{
				Shape:   c.curShape,
				X:       c.curX,
				Y:       c.curY,
				Visible: c.curVis,
			}
			c.curShape = nil
			c.pendingCur = false
			c.mu.Unlock()
			return st, true, nil
		}
		err := c.readErr
		c.mu.Unlock()
		if err != nil {
			return server.CursorState{}, false, err
		}
		select {
		case <-c.curReady:
		case <-stopCh:
			return server.CursorState{}, false, nil
		case <-c.done:
			return server.CursorState{}, false, io.EOF
		case <-ctx.Done():
			return server.CursorState{}, false, ctx.Err()
		}
	}
}

// Key sends an RFB KeyEvent for a USB HID keyboard usage.
func (c *Client) Key(usage uint16, down bool) {
	c.inputMu.Lock()
	switch usage {
	case hidLeftShift:
		c.shiftLeft = down
	case hidRightShift:
		c.shiftRight = down
	}
	var sym uint32
	var ok bool
	if down {
		sym, ok = hidToKeysym(usage, c.shiftLeft || c.shiftRight)
		if ok {
			c.pressedSyms[usage] = sym
		}
	} else {
		if prev, had := c.pressedSyms[usage]; had {
			sym, ok = prev, true
			delete(c.pressedSyms, usage)
		} else {
			sym, ok = hidToKeysym(usage, c.shiftLeft || c.shiftRight)
		}
	}
	c.inputMu.Unlock()
	if !ok {
		return
	}
	_ = c.sendKey(sym, down)
}

// Text sends RFB KeyEvent press+release pairs for each Unicode rune in text.
func (c *Client) Text(text string) {
	if text == "" {
		return
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	buf := c.writeBuf[:0]
	for _, r := range text {
		sym, ok := runeToKeysym(r)
		if !ok {
			continue
		}
		if len(buf)+16 > len(c.writeBuf) {
			if _, err := c.conn.Write(buf); err != nil {
				return
			}
			buf = c.writeBuf[:0]
		}
		buf = append(buf,
			clientKeyEvent, 1, 0, 0, byte(sym>>24), byte(sym>>16), byte(sym>>8), byte(sym),
			clientKeyEvent, 0, 0, 0, byte(sym>>24), byte(sym>>16), byte(sym>>8), byte(sym),
		)
	}
	if len(buf) > 0 {
		_, _ = c.conn.Write(buf)
	}
}

func (c *Client) sendKey(keysym uint32, down bool) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	msg := c.writeBuf[:8]
	msg[0] = clientKeyEvent
	if down {
		msg[1] = 1
	} else {
		msg[1] = 0
	}
	msg[2], msg[3] = 0, 0
	binary.BigEndian.PutUint32(msg[4:8], keysym)
	_, err := c.conn.Write(msg)
	return err
}

// Pointer sends an RFB PointerEvent for picture coordinates (x, y) and pressed
// buttons.
func (c *Client) Pointer(x, y int, buttons server.Buttons) {
	c.mu.Lock()
	w, h := c.fbW, c.fbH
	c.mu.Unlock()
	if w > 0 {
		x = max(0, min(x, w-1))
	} else {
		x = max(0, x)
	}
	if h > 0 {
		y = max(0, min(y, h-1))
	} else {
		y = max(0, y)
	}

	var mask byte
	if buttons&server.ButtonLeft != 0 {
		mask |= 1 << 0
	}
	if buttons&server.ButtonMiddle != 0 {
		mask |= 1 << 1
	}
	if buttons&server.ButtonRight != 0 {
		mask |= 1 << 2
	}

	c.inputMu.Lock()
	c.ptrX, c.ptrY = x, y
	c.ptrButtons = mask
	c.inputMu.Unlock()

	c.pushCursorPos(x, y)
	_ = c.sendPointer(mask, x, y)
}

// Wheel sends RFB wheel button clicks (buttons 4/5 vertical, 6/7 horizontal)
// from deltas in 120ths of a notch.
func (c *Client) Wheel(dx, dy int) {
	c.inputMu.Lock()
	c.wheelX += dx
	c.wheelY += dy
	stepsX := c.wheelX / 120
	stepsY := c.wheelY / 120
	c.wheelX -= stepsX * 120
	c.wheelY -= stepsY * 120
	x, y, base := c.ptrX, c.ptrY, c.ptrButtons
	c.inputMu.Unlock()

	if stepsX == 0 && stepsY == 0 {
		return
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	buf := c.writeBuf[:0]
	appendSteps := func(steps int, posBit, negBit byte) bool {
		bit := posBit
		if steps < 0 {
			bit = negBit
			steps = -steps
		}
		ux, uy := uint16(x), uint16(y)
		xh, xl, yh, yl := byte(ux>>8), byte(ux), byte(uy>>8), byte(uy)
		pressed := base | bit
		for range steps {
			if len(buf)+12 > len(c.writeBuf) {
				if _, err := c.conn.Write(buf); err != nil {
					return false
				}
				buf = c.writeBuf[:0]
			}
			buf = append(buf,
				clientPointerEvent, pressed, xh, xl, yh, yl,
				clientPointerEvent, base, xh, xl, yh, yl,
			)
		}
		return true
	}
	// Positive dy scrolls up (button 4 = bit 3), negative down (button 5 = bit 4).
	if !appendSteps(stepsY, 1<<3, 1<<4) {
		return
	}
	// Positive dx scrolls right (button 7 = bit 6), negative left (button 6 = bit 5).
	if !appendSteps(stepsX, 1<<6, 1<<5) {
		return
	}
	if len(buf) > 0 {
		_, _ = c.conn.Write(buf)
	}
}

func (c *Client) sendPointer(mask byte, x, y int) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	msg := c.writeBuf[:6]
	msg[0] = clientPointerEvent
	msg[1] = mask
	binary.BigEndian.PutUint16(msg[2:4], uint16(x))
	binary.BigEndian.PutUint16(msg[4:6], uint16(y))
	_, err := c.conn.Write(msg)
	return err
}

// Close closes the RFB connection and waits for the reader goroutine to exit.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		<-c.done
		return nil
	}
	c.closed = true
	close(c.stopCh)
	c.mu.Unlock()

	err := c.conn.Close()
	<-c.done
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
