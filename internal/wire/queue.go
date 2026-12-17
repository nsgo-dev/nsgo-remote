package wire

import (
	"math"
	"sync"
)

// maxControl bounds the control and input messages waiting; a stream that
// lets this many pile up has stopped, and the session ends.
const maxControl = 1024

// sendQueue orders what the writer sends: control, input and cursor messages
// first, then at most one waiting picture.
type sendQueue struct {
	mu      sync.Mutex
	wake    chan struct{}
	bye     *Bye
	control []Message
	picture *AccessUnit
	// broken says a picture was dropped, so units that reference it are
	// dropped too until a keyframe.
	broken bool
}

func newSendQueue() *sendQueue { return &sendQueue{wake: make(chan struct{}, 1)} }

func (q *sendQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// push queues a control or input message. A heartbeat, a view or the
// cursor's shape or position replaces the one of its type still waiting, and
// a pointer move replaces a waiting move with the same buttons just before
// it, so their latest state goes without growing the queue. A pointer delta
// adds to one with the same buttons just before it instead, since every
// delta is motion; nothing merges across a button change.
func (q *sendQueue) push(m Message) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch m.Type() {
	case TypeHeartbeat, TypeView, TypeCursorShape, TypeCursorPosition:
		for i, w := range q.control {
			if w.Type() == m.Type() {
				q.control[i] = m
				return nil
			}
		}
	case TypePointer:
		if n := len(q.control); n > 0 {
			if p, ok := q.control[n-1].(*Pointer); ok && p.Buttons == m.(*Pointer).Buttons {
				q.control[n-1] = m
				return nil
			}
		}
	case TypePointerDelta:
		if n := len(q.control); n > 0 {
			d := m.(*PointerDelta)
			if p, ok := q.control[n-1].(*PointerDelta); ok && p.Buttons == d.Buttons {
				q.control[n-1] = &PointerDelta{DX: addDelta(p.DX, d.DX), DY: addDelta(p.DY, d.DY), Buttons: d.Buttons}
				return nil
			}
		}
	}
	if len(q.control) >= maxControl {
		return ErrQueueFull
	}
	q.control = append(q.control, m)
	q.signal()
	return nil
}

// pushBye queues the session's end ahead of everything else.
func (q *sendQueue) pushBye(m *Bye) {
	q.mu.Lock()
	q.bye = m
	q.mu.Unlock()
	q.signal()
}

// pushPicture makes au the waiting picture and returns how many units were
// dropped: the one it replaced, and au itself when it is not a keyframe
// after a drop, since it references what was dropped.
func (q *sendQueue) pushPicture(au *AccessUnit) (dropped int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.picture != nil {
		q.picture = nil
		q.broken = true
		dropped++
	}
	if q.broken && !au.Key {
		return dropped + 1
	}
	q.picture, q.broken = au, false
	q.signal()
	return dropped
}

// pop takes the next message to write: the bye, then control and input in
// order, then the waiting picture unless picture is false. It returns nil
// when none waits.
func (q *sendQueue) pop(picture bool) Message {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case q.bye != nil:
		m := q.bye
		q.bye = nil
		return m
	case len(q.control) > 0:
		m := q.control[0]
		q.control[0] = nil
		q.control = q.control[1:]
		if len(q.control) == 0 {
			q.control = nil
		}
		return m
	case picture && q.picture != nil:
		m := q.picture
		q.picture = nil
		return m
	}
	return nil
}

// addDelta sums two deltas, saturating at int32's bounds.
func addDelta(a, b int32) int32 {
	return int32(max(math.MinInt32, min(math.MaxInt32, int64(a)+int64(b))))
}
