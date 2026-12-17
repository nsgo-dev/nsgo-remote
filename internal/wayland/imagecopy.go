//go:build linux

package wayland

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Requests and events of wl_output, ext-output-image-capture-source and
// ext-image-copy-capture, by opcode.
const (
	outputGeometry = 0
	outputName     = 4

	SourceManagerCreateSource = 0
	SourceDestroy             = 0

	CopyManagerCreateSession              = 0
	CopyManagerCreatePointerCursorSession = 1

	sessionCreateFrame = 0
	sessionDestroy     = 1
	sessionBufferSize  = 0
	sessionShmFormat   = 1
	sessionDone        = 4
	sessionStopped     = 5

	frameDestroy          = 0
	frameAttachBuffer     = 1
	frameDamageBuffer     = 2
	frameCapture          = 3
	framePresentationTime = 2
	frameReady            = 3
	frameFailed           = 4
)

// CopyPaintCursors is ext-image-copy-capture's option painting cursors into
// the image.
const CopyPaintCursors = 1

// Reasons ext-image-copy-capture fails a capture with.
const (
	FailedUnknown           = 0
	FailedBufferConstraints = 1
	FailedStopped           = 2
)

// PrimaryOutput binds the compositor's outputs and returns the wl_output of
// the one the server shows, as Primary chooses, with its name. It reads
// events, so it must come before another goroutine dispatches them.
func (c *Conn) PrimaryOutput() (id uint32, name string, err error) {
	return c.Output("")
}

// Output binds the compositor's outputs and returns the wl_output of the
// one named name, the primary one for "", as PrimaryOutput does.
func (c *Conn) Output(want string) (id uint32, name string, err error) {
	var ids []uint32
	var list []Output
	for _, g := range c.Globals() {
		if g.Interface != "wl_output" {
			continue
		}
		i := len(list)
		list = append(list, Output{})
		o, _ := c.Bind(g, 4, func(e *Event) {
			switch e.Opcode {
			case outputGeometry:
				list[i].X, list[i].Y = int(e.Int()), int(e.Int())
			case outputName:
				list[i].Name = e.String()
			}
		})
		ids = append(ids, o)
	}
	if err := c.Roundtrip(); err != nil {
		return 0, "", err
	}
	i := Primary(list)
	if want != "" {
		i = slices.IndexFunc(list, func(o Output) bool { return o.Name == want })
	}
	if i < 0 {
		if want != "" {
			return 0, "", fmt.Errorf("wayland: the compositor has no output %s", want)
		}
		return 0, "", errNoOutput
	}
	return ids[i], list[i].Name, nil
}

var errNoOutput = errors.New("wayland: the compositor has no output")

// CopySession is an ext-image-copy-capture session, which copies its
// source's image into buffers of the size and formats the compositor asks
// for. Its events arrive on the goroutine dispatching them.
type CopySession struct {
	conn *Conn
	id   uint32

	mu       sync.Mutex
	width    int
	height   int
	formats  []uint32
	incoming []uint32
	// gen counts the sets of constraints the compositor sent.
	gen     int
	stopped bool
	change  func()
}

// Constraints are what a session's buffers must be.
type Constraints struct {
	Width, Height int
	// Formats are the wl_shm formats the compositor copies into.
	Formats []uint32
	// Gen counts the sets of constraints the compositor has sent; zero
	// means none yet.
	Gen int
}

// NewCopySession makes a session whose object create asks the compositor
// for, by its new ID. change, which may be nil, is called after each set of
// constraints and once the session stops, from the goroutine dispatching
// events.
func (c *Conn) NewCopySession(create func(id uint32) error, change func()) (*CopySession, error) {
	s := &CopySession{conn: c, change: change}
	s.id = c.NewObject(s.onEvent)
	if err := create(s.id); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *CopySession) onEvent(e *Event) {
	s.mu.Lock()
	switch e.Opcode {
	case sessionBufferSize:
		s.width, s.height = int(e.Uint()), int(e.Uint())
	case sessionShmFormat:
		s.incoming = append(s.incoming, e.Uint())
	case sessionDone:
		s.formats, s.incoming = s.incoming, nil
		s.gen++
	case sessionStopped:
		s.stopped = true
	default:
		s.mu.Unlock()
		return
	}
	notify := e.Opcode == sessionDone || e.Opcode == sessionStopped
	s.mu.Unlock()
	if notify && s.change != nil {
		s.change()
	}
}

// Constraints returns the session's latest constraints, and whether the
// session has stopped.
func (s *CopySession) Constraints() (Constraints, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Constraints{Width: s.width, Height: s.height, Formats: slices.Clone(s.formats), Gen: s.gen}, s.stopped
}

// Capture copies the source into b, whose whole area is damaged so the
// compositor fills it all. Unless it is the session's first, the compositor
// may wait for the source to change first. done gets the time the copied
// image was presented, or the reason the capture failed, from the
// goroutine dispatching events.
func (s *CopySession) Capture(b *Buffer, done func(at time.Time, failed int, ok bool)) {
	var at time.Time
	frame := s.conn.NewObject(nil)
	s.conn.Handle(frame, func(e *Event) {
		switch e.Opcode {
		case framePresentationTime:
			hi, lo, nsec := e.Uint(), e.Uint(), e.Uint()
			at = Monotonic(uint64(hi)<<32|uint64(lo), nsec)
		case frameReady:
			s.conn.Request(frame, frameDestroy)
			if at.IsZero() {
				at = time.Now()
			}
			done(at, 0, true)
		case frameFailed:
			reason := int(e.Uint())
			s.conn.Request(frame, frameDestroy)
			done(time.Time{}, reason, false)
		}
	})
	s.conn.Request(s.id, sessionCreateFrame, frame)
	s.conn.Request(frame, frameAttachBuffer, b.ID)
	s.conn.Request(frame, frameDamageBuffer, int32(0), int32(0), int32(b.Width), int32(b.Height))
	s.conn.Request(frame, frameCapture)
}

// Destroy ends the session.
func (s *CopySession) Destroy() { s.conn.Request(s.id, sessionDestroy) }

// Choose returns the format of formats a client takes best from prefer,
// which lists them best first, or false.
func Choose(formats, prefer []uint32) (uint32, bool) {
	for _, f := range prefer {
		if slices.Contains(formats, f) {
			return f, true
		}
	}
	return 0, false
}
