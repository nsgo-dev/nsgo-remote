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
// injector. Consecutive same-button pointer moves and deltas, and short
// texts, coalesce in place and never grow the queue.
const maxInputQueue = 1024

// maxQueuedText bounds how far waiting texts join, in bytes.
const maxQueuedText = 4096

// inputQueue decouples input injection from Conn.Receive, coalescing
// consecutive same-button pointer moves and deltas and texts while preserving
// strict ordering across button changes, wheel events, keys, text and SAS.
type inputQueue struct {
	mu          sync.Mutex
	cond        *sync.Cond
	buf         []inputEvent // power-of-2 ring buffer, up to maxInputQueue
	head        int
	count       int
	hasButtons  bool
	lastButtons Buttons
	closed      bool
	done        chan struct{}
}

func newInputQueue(inj Injector, sendSAS func(), textError func(error)) *inputQueue {
	q := &inputQueue{done: make(chan struct{})}
	q.cond = sync.NewCond(&q.mu)
	go q.run(inj, sendSAS, textError)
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
	if !ev.transition && q.count > 0 {
		tail := &q.buf[(q.head+q.count-1)&(len(q.buf)-1)]
		if !tail.transition && tail.kind == ev.kind && tail.buttons == ev.buttons {
			switch ev.kind {
			case inputPointer:
				tail.x, tail.y = ev.x, ev.y
				return
			case inputPointerDelta:
				tail.x += ev.x
				tail.y += ev.y
				return
			case inputText:
				if len(tail.text)+len(ev.text) <= maxQueuedText {
					tail.text += ev.text
					return
				}
			}
		}
	}
	for q.count >= maxInputQueue && !q.closed {
		q.cond.Wait()
	}
	if q.closed {
		return
	}
	if q.count == len(q.buf) {
		newCap := 16
		if len(q.buf) > 0 {
			newCap = min(maxInputQueue, len(q.buf)*2)
		}
		nb := make([]inputEvent, newCap)
		if q.count > 0 {
			n := copy(nb, q.buf[q.head:])
			copy(nb[n:], q.buf[:q.head])
		}
		q.buf = nb
		q.head = 0
	}
	q.buf[(q.head+q.count)&(len(q.buf)-1)] = ev
	q.count++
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

func (q *inputQueue) run(inj Injector, sendSAS func(), textError func(error)) {
	defer close(q.done)
	deltaInj, _ := inj.(PointerDeltaInjector)
	sasInj, _ := inj.(SASInjector)
	typer, _ := inj.(TextTyper)
	for {
		q.mu.Lock()
		for q.count == 0 && !q.closed {
			q.cond.Wait()
		}
		if q.count == 0 && q.closed {
			q.mu.Unlock()
			return
		}
		ev := q.buf[q.head]
		q.buf[q.head] = inputEvent{}
		q.head = (q.head + 1) & (len(q.buf) - 1)
		q.count--
		if q.count == maxInputQueue-1 {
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
			if typer != nil {
				if err := typer.TypeText(ev.text); err != nil && textError != nil {
					textError(err)
				}
			} else if inj != nil {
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
