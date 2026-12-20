package server

import "sync"

type inputKind uint8

const (
	inputPointer inputKind = iota
	inputPointerDelta
	inputKey
	inputText
	inputWheel
	inputSAS
)

type inputEvent struct {
	kind       inputKind
	x, y       int
	buttons    Buttons
	transition bool
	usage      uint16
	down       bool
	text       string
}

// maxInputQueue bounds non-coalesced input events waiting for a slow
// injector. Consecutive same-button pointer moves and deltas coalesce in
// place and never grow the queue.
const maxInputQueue = 1024

// inputQueue decouples input injection from Conn.Receive, coalescing
// consecutive same-button pointer moves and deltas while preserving strict
// ordering across button changes, wheel events, keys, text and SAS.
type inputQueue struct {
	mu          sync.Mutex
	cond        *sync.Cond
	items       []inputEvent
	hasButtons  bool
	lastButtons Buttons
	closed      bool
	done        chan struct{}
}

func newInputQueue(inj Injector, sendSAS func()) *inputQueue {
	q := &inputQueue{done: make(chan struct{})}
	q.cond = sync.NewCond(&q.mu)
	go q.run(inj, sendSAS)
	return q
}

func (q *inputQueue) push(ev inputEvent) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	if ev.kind == inputPointer || ev.kind == inputPointerDelta {
		if q.hasButtons && ev.buttons != q.lastButtons {
			ev.transition = true
		} else if !q.hasButtons && ev.buttons != 0 {
			ev.transition = true
		}
		q.hasButtons = true
		q.lastButtons = ev.buttons
	}
	if !ev.transition {
		if n := len(q.items); n > 0 {
			tail := &q.items[n-1]
			if !tail.transition && tail.kind == ev.kind && tail.buttons == ev.buttons {
				switch ev.kind {
				case inputPointer:
					tail.x, tail.y = ev.x, ev.y
					return
				case inputPointerDelta:
					tail.x += ev.x
					tail.y += ev.y
					return
				}
			}
		}
	}
	for len(q.items) >= maxInputQueue && !q.closed {
		q.cond.Wait()
	}
	if q.closed {
		return
	}
	q.items = append(q.items, ev)
	q.cond.Signal()
}

// close drains all queued input events on the worker and waits until it
// exits so ReleaseAll runs without racing injection.
func (q *inputQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
	<-q.done
}

func (q *inputQueue) run(inj Injector, sendSAS func()) {
	defer close(q.done)
	deltaInj, _ := inj.(PointerDeltaInjector)
	sasInj, _ := inj.(SASInjector)
	for {
		q.mu.Lock()
		for len(q.items) == 0 && !q.closed {
			q.cond.Wait()
		}
		if len(q.items) == 0 && q.closed {
			q.mu.Unlock()
			return
		}
		ev := q.items[0]
		copy(q.items, q.items[1:])
		q.items[len(q.items)-1] = inputEvent{}
		q.items = q.items[:len(q.items)-1]
		if len(q.items) == maxInputQueue-1 {
			q.cond.Broadcast()
		}
		q.mu.Unlock()

		switch ev.kind {
		case inputPointer:
			if inj != nil {
				inj.Pointer(ev.x, ev.y, ev.buttons)
			}
		case inputPointerDelta:
			if deltaInj != nil {
				deltaInj.PointerDelta(ev.x, ev.y, ev.buttons)
			}
		case inputKey:
			if inj != nil {
				inj.Key(ev.usage, ev.down)
			}
		case inputText:
			if inj != nil {
				inj.Text(ev.text)
			}
		case inputWheel:
			if inj != nil {
				inj.Wheel(ev.x, ev.y)
			}
		case inputSAS:
			if sendSAS != nil {
				sendSAS()
			} else if sasInj != nil {
				sasInj.SendSAS()
			}
		}
	}
}
