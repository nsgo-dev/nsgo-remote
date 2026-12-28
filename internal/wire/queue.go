package wire

import (
	"math"
	"sync"
)

// maxControl bounds the control and input messages waiting; a stream that
// lets this many pile up has stopped, and the session ends.
const maxControl = 1024

// maxBulk bounds the clipboard and file messages waiting; senders wait for
// room instead of growing the queue.
const maxBulk = 4

// maxAudio bounds the sound packets waiting, about 160 ms of 10 ms packets;
// a stream that falls further behind loses the oldest, so the sound played
// stays close to the picture rather than late.
const maxAudio = 16

// sendQueue orders what the writer sends: control, input and cursor messages
// first, then sound, then at most one waiting picture, then clipboard and
// file messages.
type sendQueue struct {
	mu      sync.Mutex
	wake    chan struct{}
	bye     *Bye
	control []Message
	// controlBacking retains control's backing array across drain cycles so
	// steady-state pushes avoid heap allocations while preserving len(control).
	controlBacking []Message
	// buttons are the last pointer message's, and turned whether they
	// changed with it, so that it stays where it is.
	buttons      Buttons
	turned       bool
	audio        []*Audio
	audioBacking [maxAudio]*Audio
	picture      *AccessUnit
	// pictureAt is when the waiting picture was queued, and poppedAt when
	// the one pop last returned was; only the writer reads poppedAt.
	pictureAt, poppedAt int64
	bulk                []Message
	bulkBacking         [maxBulk]Message
	// room is closed when a bulk message leaves, waking senders waiting
	// for room.
	room chan struct{}
	// broken says a picture was dropped, so units that reference it are
	// dropped too until a keyframe.
	broken bool
}

func newSendQueue() *sendQueue {
	return &sendQueue{wake: make(chan struct{}, 1), room: make(chan struct{})}
}

func (q *sendQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// push queues a control or input message. A heartbeat, a view, the
// display list or the cursor's shape or position replaces the one of its
// type still waiting, and a pointer move replaces a waiting move with the
// same buttons just before it, so their latest state goes without growing
// the queue. One that pressed or released a button stays, as it says where.
// A pointer delta adds to one with the same buttons just before it instead,
// since every delta is motion; nothing merges across a button change.
func (q *sendQueue) push(m Message) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch m.Type() {
	case TypeHeartbeat, TypeView, TypeCursorShape, TypeCursorPosition, TypeDisplayList:
		for i, w := range q.control {
			if w.Type() == m.Type() {
				q.control[i] = m
				return nil
			}
		}
	case TypePointer:
		b := m.(*Pointer).Buttons
		if n := len(q.control); n > 0 && !q.turned {
			if p, ok := q.control[n-1].(*Pointer); ok && p.Buttons == b {
				q.control[n-1] = m
				return nil
			}
		}
		q.buttons, q.turned = b, b != q.buttons
	case TypePointerDelta:
		if n := len(q.control); n > 0 {
			d := m.(*PointerDelta)
			if p, ok := q.control[n-1].(*PointerDelta); ok && p.Buttons == d.Buttons {
				q.control[n-1] = &PointerDelta{DX: addDelta(p.DX, d.DX), DY: addDelta(p.DY, d.DY), Buttons: d.Buttons}
				return nil
			}
		}
		q.buttons, q.turned = m.(*PointerDelta).Buttons, false
	}
	if len(q.control) >= maxControl {
		return ErrQueueFull
	}
	if len(q.control) == cap(q.control) {
		if q.controlBacking == nil {
			q.controlBacking = make([]Message, 0, 16)
			q.control = q.controlBacking[:0]
		} else if len(q.control) < cap(q.controlBacking) {
			n := copy(q.controlBacking[:cap(q.controlBacking)], q.control)
			clear(q.controlBacking[n:cap(q.controlBacking)])
			q.control = q.controlBacking[:n]
		} else {
			newCap := min(maxControl, cap(q.controlBacking)*2)
			nb := make([]Message, len(q.control), newCap)
			copy(nb, q.control)
			q.controlBacking = nb[:0]
			q.control = nb
		}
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

// pushPicture makes au, queued at the session clock's at, the waiting
// picture and returns how many units were dropped: the one it replaced, and
// au itself when it is not a keyframe after a drop, since it references what
// was dropped.
func (q *sendQueue) pushPicture(au *AccessUnit, at int64) (dropped int) {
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
	q.picture, q.pictureAt, q.broken = au, at, false
	q.signal()
	return dropped
}

// pushAudio queues a sound packet behind control and ahead of pictures,
// dropping the oldest waiting when the lane is full; it returns how many it
// dropped.
func (q *sendQueue) pushAudio(m *Audio) (dropped int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.audio) >= maxAudio {
		q.audio[0] = nil
		q.audio = q.audio[1:]
		dropped = 1
	}
	if len(q.audio) == cap(q.audio) {
		n := copy(q.audioBacking[:], q.audio)
		clear(q.audioBacking[n:])
		q.audio = q.audioBacking[:n]
	}
	q.audio = append(q.audio, m)
	q.signal()
	return dropped
}

// pushBulk queues a clipboard or file message behind everything else, or
// returns a channel closed once there may be room for it.
func (q *sendQueue) pushBulk(m Message) (wait <-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.bulk) >= maxBulk {
		return q.room
	}
	if len(q.bulk) == cap(q.bulk) {
		n := copy(q.bulkBacking[:], q.bulk)
		clear(q.bulkBacking[n:])
		q.bulk = q.bulkBacking[:n]
	}
	q.bulk = append(q.bulk, m)
	q.signal()
	return nil
}

// pop takes the next message to write: the bye, then control and input in
// order, then sound, then the waiting picture unless picture is false, then
// the oldest bulk message unless bulk is false. It returns nil when none
// waits.
func (q *sendQueue) pop(picture, bulk bool) Message {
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
			q.control = q.controlBacking[:0]
		}
		return m
	case len(q.audio) > 0:
		m := q.audio[0]
		q.audio[0] = nil
		q.audio = q.audio[1:]
		if len(q.audio) == 0 {
			q.audio = q.audioBacking[:0]
		}
		return m
	case picture && q.picture != nil:
		m := q.picture
		q.picture, q.poppedAt = nil, q.pictureAt
		return m
	case bulk && len(q.bulk) > 0:
		m := q.bulk[0]
		q.bulk[0] = nil
		q.bulk = q.bulk[1:]
		if len(q.bulk) == 0 {
			q.bulk = q.bulkBacking[:0]
		}
		close(q.room)
		q.room = make(chan struct{})
		return m
	}
	return nil
}

// addDelta sums two deltas, saturating at int32's bounds.
func addDelta(a, b int32) int32 {
	return int32(max(math.MinInt32, min(math.MaxInt32, int64(a)+int64(b))))
}
