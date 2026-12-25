package server

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/adapt"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// refFrame is an optional interface implemented by capture frames whose
// backing storage is reference-counted across multiple codec encoders.
type refFrame interface {
	Retain()
	Done()
}

func releaseFrame(f Frame) {
	if d, ok := f.(interface{ Done() }); ok {
		d.Done()
	}
}

// captureHub captures frames once and fans them out through one shared encoder
// per active codec. It starts when the first session attaches and stops cleanly
// when the last session detaches.
type captureHub struct {
	capturer Capturer
	encoders Encoders

	mu      sync.Mutex
	streams map[string]*codecStream
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

type codecStream struct {
	codec    string
	sessions map[*session]struct{}
	keyframe atomic.Bool

	// mu guards enc and closed between captureHub.run and detach.
	mu     sync.Mutex
	enc    Encoder
	closed bool

	// Fields below are owned exclusively by captureHub.run.
	rate      BitRateEncoder
	bitRate   int
	width     int
	height    int
	ctrl      *adapt.Controller
	adaptSess *session
	sent      time.Time
}

type activeCodec struct {
	cs       *codecStream
	sessions []*session
}

func newCaptureHub(c Capturer, e Encoders) *captureHub {
	return &captureHub{
		capturer: c,
		encoders: e,
		streams:  map[string]*codecStream{},
	}
}

func (h *captureHub) attach(s *session) {
	h.mu.Lock()
	for !h.running && h.done != nil {
		done := h.done
		h.mu.Unlock()
		<-done
		h.mu.Lock()
	}
	cs := h.streams[s.codec]
	if cs == nil {
		cs = &codecStream{
			codec:    s.codec,
			sessions: map[*session]struct{}{},
			ctrl:     adapt.New(adaptConfig),
		}
		h.streams[s.codec] = cs
	}
	cs.sessions[s] = struct{}{}
	cs.keyframe.Store(true)
	if !h.running {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		h.running = true
		h.cancel = cancel
		h.done = done
		go h.run(ctx, done)
	}
	h.mu.Unlock()
}

func (h *captureHub) detach(s *session) {
	h.mu.Lock()
	var orphaned *codecStream
	if cs := h.streams[s.codec]; cs != nil {
		delete(cs.sessions, s)
		if len(cs.sessions) == 0 {
			delete(h.streams, s.codec)
			orphaned = cs
		}
	}
	empty := len(h.streams) == 0
	var cancel context.CancelFunc
	var done chan struct{}
	if empty && h.running {
		cancel, done = h.cancel, h.done
		h.running = false
		h.cancel = nil
	}
	h.mu.Unlock()

	if orphaned != nil {
		orphaned.closeEncoder()
	}
	if cancel != nil {
		cancel()
		<-done
	}
}

func (h *captureHub) requestKeyframe(codec string) {
	h.mu.Lock()
	if cs := h.streams[codec]; cs != nil {
		cs.keyframe.Store(true)
	}
	h.mu.Unlock()
}

func (h *captureHub) requestKeyframeAll() {
	h.mu.Lock()
	for _, cs := range h.streams {
		cs.keyframe.Store(true)
	}
	h.mu.Unlock()
}

func (cs *codecStream) closeEncoder() {
	cs.mu.Lock()
	cs.closed = true
	enc := cs.enc
	cs.enc = nil
	cs.mu.Unlock()
	if enc != nil {
		enc.Close()
	}
}

func (h *captureHub) snapshot() []activeCodec {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.streams) == 0 {
		return nil
	}
	out := make([]activeCodec, 0, len(h.streams))
	for _, cs := range h.streams {
		if len(cs.sessions) == 0 {
			continue
		}
		ss := make([]*session, 0, len(cs.sessions))
		for s := range cs.sessions {
			ss = append(ss, s)
		}
		out = append(out, activeCodec{cs: cs, sessions: ss})
	}
	return out
}

func (h *captureHub) nextWait(active []activeCodec) time.Duration {
	if len(active) == 0 {
		return 0
	}
	minWait := time.Duration(-1)
	for _, ac := range active {
		if len(ac.sessions) != 1 || ac.cs.ctrl == nil {
			return 0
		}
		interval := ac.cs.ctrl.Interval()
		if interval <= 0 {
			return 0
		}
		w := time.Until(ac.cs.sent.Add(interval))
		if w <= 0 {
			return 0
		}
		if minWait < 0 || w < minWait {
			minWait = w
		}
	}
	if minWait < 0 {
		return 0
	}
	return minWait
}

func (h *captureHub) run(ctx context.Context, done chan struct{}) {
	// A capture that fails ends here on its own, and a capturer that keeps a
	// desktop session open for ctx, as the portal's does, closes it with ctx.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
		h.mu.Lock()
		var leftover []*codecStream
		for _, cs := range h.streams {
			leftover = append(leftover, cs)
		}
		h.mu.Unlock()
		for _, cs := range leftover {
			cs.closeEncoder()
		}
		h.mu.Lock()
		if h.done == done {
			h.running = false
			h.cancel = nil
			h.done = nil
		}
		h.mu.Unlock()
		close(done)
	}()

	for {
		active := h.snapshot()
		if wait := h.nextWait(active); wait > 0 {
			if timer == nil {
				timer = time.NewTimer(wait)
			} else {
				timer.Reset(wait)
			}
			select {
			case <-timer.C:
			case <-ctx.Done():
				return
			}
		}

		frame, err := h.capturer.Next(ctx)
		if err != nil {
			if ctx.Err() == nil {
				h.failAll(err)
			}
			return
		}
		capturedAt := frame.Time()

		active = h.snapshot()
		if len(active) == 0 {
			releaseFrame(frame)
			continue
		}
		if len(active) > 1 {
			if rf, ok := frame.(refFrame); ok {
				for range len(active) - 1 {
					rf.Retain()
				}
			}
		}
		for _, ac := range active {
			h.encodeCodec(ac.cs, ac.sessions, frame, capturedAt, len(active) > 1)
		}
	}
}

func (h *captureHub) failAll(err error) {
	h.mu.Lock()
	var all []*session
	for _, cs := range h.streams {
		for s := range cs.sessions {
			all = append(all, s)
		}
	}
	h.running = false
	h.cancel = nil
	h.mu.Unlock()
	for _, s := range all {
		s.end(err)
	}
}

func (h *captureHub) encodeCodec(cs *codecStream, sessions []*session, frame Frame, capturedAt time.Time, multiCodec bool) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.closed {
		releaseFrame(frame)
		return
	}

	// Update per-codec adaptation. When a single session uses this codec,
	// follow its link identically to single-session mode. When multiple
	// sessions share this codec, run at full rate so a slow viewer never
	// degrades fast viewers.
	if len(sessions) == 1 {
		if cs.adaptSess != sessions[0] {
			cs.adaptSess = sessions[0]
			cs.ctrl = adapt.New(adaptConfig)
			if cs.rate != nil {
				cs.ctrl.SetMax(cs.rate.MaxBitRate())
			}
		}
		if multiCodec {
			if interval := cs.ctrl.Interval(); interval > 0 && time.Now().Before(cs.sent.Add(interval)) {
				releaseFrame(frame)
				return
			}
		}
	} else if cs.adaptSess != nil {
		cs.adaptSess = nil
		cs.ctrl = adapt.New(adaptConfig)
		if cs.rate != nil {
			maxRate := cs.rate.MaxBitRate()
			cs.ctrl.SetMax(maxRate)
			if cs.bitRate != maxRate && cs.rate.SetBitRate(maxRate) == nil {
				cs.bitRate = maxRate
			}
		}
	}

	w, fh := frame.Size()
	if cs.enc == nil || w != cs.width || fh != cs.height {
		if cs.enc != nil {
			cs.enc.Close()
			cs.enc = nil
		}
		enc, err := h.encoders.New(cs.codec, w, fh)
		if err != nil {
			releaseFrame(frame)
			for _, s := range sessions {
				s.end(err)
			}
			return
		}
		cs.enc = enc
		cs.width, cs.height = w, fh
		cs.keyframe.Store(true)
		cs.rate, _ = enc.(BitRateEncoder)
		cs.bitRate = 0
		if cs.rate != nil {
			cs.bitRate = cs.rate.MaxBitRate()
		}
		cs.ctrl.SetMax(cs.bitRate)
	}

	if len(sessions) == 1 {
		cs.ctrl.Update(time.Now(), sessions[0].conn.Stats())
		if b := cs.ctrl.BitRate(); cs.rate != nil && b != cs.bitRate {
			if cs.rate.SetBitRate(b) == nil {
				cs.bitRate = b
			} else {
				cs.rate = nil
				cs.ctrl.SetMax(0)
			}
		}
	}

	unit, key, err := cs.enc.Encode(frame, cs.keyframe.Swap(false))
	if err != nil {
		for _, s := range sessions {
			s.end(err)
		}
		return
	}
	if unit == nil {
		return
	}
	cs.sent = time.Now()
	for _, s := range sessions {
		au := &wire.AccessUnit{
			Width:  uint32(cs.width),
			Height: uint32(cs.height),
			Time:   s.conn.Clock(capturedAt),
			Key:    key,
			Data:   unit,
		}
		if s.conn.SendPicture(au) > 0 {
			cs.keyframe.Store(true)
		}
	}
}

// cursorHub reads the server's cursor once and broadcasts shape and position
// updates to all attached sessions, sending the latest known state immediately
// to newly joining sessions.
type cursorHub struct {
	cursor Cursor

	mu        sync.Mutex
	sessions  map[*session]struct{}
	lastShape *wire.CursorShape
	lastPos   *wire.CursorPosition
	running   bool
	cancel    context.CancelFunc
	done      chan struct{}
}

func newCursorHub(c Cursor) *cursorHub {
	return &cursorHub{
		cursor:   c,
		sessions: map[*session]struct{}{},
	}
}

func (h *cursorHub) attach(s *session) {
	h.mu.Lock()
	for !h.running && h.done != nil {
		done := h.done
		h.mu.Unlock()
		<-done
		h.mu.Lock()
	}
	if h.running {
		if h.lastShape != nil {
			_ = s.conn.Send(h.lastShape)
		}
		if h.lastPos != nil {
			_ = s.conn.Send(h.lastPos)
		}
	} else {
		h.lastShape = nil
		h.lastPos = nil
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		h.running = true
		h.cancel = cancel
		h.done = done
		go h.run(ctx, done)
	}
	h.sessions[s] = struct{}{}
	h.mu.Unlock()
}

func (h *cursorHub) detach(s *session) {
	h.mu.Lock()
	delete(h.sessions, s)
	empty := len(h.sessions) == 0
	var cancel context.CancelFunc
	var done chan struct{}
	if empty && h.running {
		cancel, done = h.cancel, h.done
		h.running = false
		h.cancel = nil
	}
	h.mu.Unlock()

	if cancel != nil {
		cancel()
		<-done
	}
}

func (h *cursorHub) run(ctx context.Context, done chan struct{}) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		h.mu.Lock()
		if h.done == done {
			h.running = false
			h.cancel = nil
			h.done = nil
		}
		h.mu.Unlock()
		close(done)
	}()
	for {
		st, err := h.cursor.Next(ctx)
		if err != nil {
			if ctx.Err() == nil {
				h.mu.Lock()
				var all []*session
				for s := range h.sessions {
					all = append(all, s)
				}
				h.running = false
				h.cancel = nil
				h.mu.Unlock()
				for _, s := range all {
					s.end(err)
				}
			}
			return
		}
		var shape *wire.CursorShape
		if sh := st.Shape; sh != nil {
			shape = &wire.CursorShape{
				Width:  uint32(sh.Width),
				Height: uint32(sh.Height),
				HotX:   uint32(sh.HotX),
				HotY:   uint32(sh.HotY),
				Pixels: slices.Clone(sh.Pixels),
			}
		}
		pos := &wire.CursorPosition{X: int32(st.X), Y: int32(st.Y), Visible: st.Visible}

		h.mu.Lock()
		if shape != nil {
			h.lastShape = shape
		}
		h.lastPos = pos
		for s := range h.sessions {
			if shape != nil {
				_ = s.conn.Send(shape)
			}
			_ = s.conn.Send(pos)
		}
		h.mu.Unlock()
	}
}

// audioHub runs a single audio capture and Opus encoder loop while at least
// one CapAudio session is attached, fanning out encoded packets stamped with
// each session's own clock.
type audioHub struct {
	source  AudioSource
	encoder func() (AudioEncoder, error)

	mu       sync.Mutex
	sessions map[*session]struct{}
	running  bool
	cancel   context.CancelFunc
	done     chan struct{}
}

func newAudioHub(src AudioSource, enc func() (AudioEncoder, error)) *audioHub {
	return &audioHub{
		source:   src,
		encoder:  enc,
		sessions: map[*session]struct{}{},
	}
}

func (h *audioHub) attach(s *session) {
	h.mu.Lock()
	for !h.running && h.done != nil {
		done := h.done
		h.mu.Unlock()
		<-done
		h.mu.Lock()
	}
	h.sessions[s] = struct{}{}
	if !h.running {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		h.running = true
		h.cancel = cancel
		h.done = done
		go h.run(ctx, done)
	}
	h.mu.Unlock()
}

func (h *audioHub) detach(s *session) {
	h.mu.Lock()
	delete(h.sessions, s)
	empty := len(h.sessions) == 0
	var cancel context.CancelFunc
	var done chan struct{}
	if empty && h.running {
		cancel, done = h.cancel, h.done
		h.running = false
		h.cancel = nil
	}
	h.mu.Unlock()

	if cancel != nil {
		cancel()
		<-done
	}
}

func (h *audioHub) run(ctx context.Context, done chan struct{}) {
	defer func() {
		h.mu.Lock()
		if h.done == done {
			h.running = false
			h.cancel = nil
			h.done = nil
		}
		h.mu.Unlock()
		close(done)
	}()
	open := h.encoder
	if open == nil {
		open = NewOpusEncoder
	}
	for {
		enc, err := open()
		if err != nil {
			return // no encoder now means none later
		}
		h.captureSound(ctx, enc)
		enc.Close()
		t := time.NewTimer(time.Duration(audioRetry.Load()))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (h *audioHub) captureSound(ctx context.Context, enc AudioEncoder) {
	c, err := h.source.Open()
	if err != nil {
		return
	}
	defer c.Close()
	var f audioFramer
	for {
		pcm, at, err := c.Read(ctx)
		if err != nil {
			return
		}
		failed := false
		f.add(pcm, at, func(frame []float32, at time.Time) {
			if failed {
				return
			}
			pkt, err := enc.Encode(frame)
			if err != nil {
				failed = true
				return
			}
			if len(pkt) > 0 {
				h.mu.Lock()
				for s := range h.sessions {
					s.conn.SendAudio(&wire.Audio{Time: s.conn.Clock(at), Data: pkt})
				}
				h.mu.Unlock()
			}
		})
		if failed {
			return
		}
	}
}
