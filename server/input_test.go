package server

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type blockingInjector struct {
	mu      sync.Mutex
	events  []string
	started chan struct{}
	gate    chan struct{}
	gated   bool
}

func (b *blockingInjector) record(ev string) {
	b.mu.Lock()
	first := !b.gated
	if first && b.gate != nil {
		b.gated = true
	}
	b.mu.Unlock()
	if first && b.gate != nil {
		close(b.started)
		<-b.gate
	}
	b.mu.Lock()
	b.events = append(b.events, ev)
	b.mu.Unlock()
}

func (b *blockingInjector) Key(u uint16, down bool) { b.record(fmt.Sprintf("key %#x %v", u, down)) }
func (b *blockingInjector) Text(t string)           { b.record("text " + t) }
func (b *blockingInjector) Pointer(x, y int, btns Buttons) {
	b.record(fmt.Sprintf("ptr %d,%d %d", x, y, btns))
}
func (b *blockingInjector) PointerDelta(dx, dy int, b2 Buttons) {
	b.record(fmt.Sprintf("delta %d,%d %d", dx, dy, b2))
}
func (b *blockingInjector) Wheel(dx, dy int) { b.record(fmt.Sprintf("wheel %d,%d", dx, dy)) }

func TestInputQueueCoalescesAndOrders(t *testing.T) {
	inj := &blockingInjector{started: make(chan struct{}), gate: make(chan struct{})}
	q := newInputQueue(inj, nil, nil)

	// Block the worker on the first event so subsequent pushes pile up.
	q.push(inputEvent{kind: inputPointer, x: 1, y: 1, buttons: 0})
	<-inj.started

	// Motion-only moves with buttons=0 coalesce to (30, 40).
	q.push(inputEvent{kind: inputPointer, x: 10, y: 10, buttons: 0})
	q.push(inputEvent{kind: inputPointer, x: 20, y: 20, buttons: 0})
	q.push(inputEvent{kind: inputPointer, x: 30, y: 40, buttons: 0})

	// Button press MUST NOT overwrite (30, 40, 0); it follows after it.
	q.push(inputEvent{kind: inputPointer, x: 30, y: 40, buttons: ButtonLeft})
	// Dragging with ButtonLeft held coalesces to (50, 60, ButtonLeft).
	q.push(inputEvent{kind: inputPointer, x: 40, y: 50, buttons: ButtonLeft})
	q.push(inputEvent{kind: inputPointer, x: 50, y: 60, buttons: ButtonLeft})
	// Button release follows after the latest drag position.
	q.push(inputEvent{kind: inputPointer, x: 50, y: 60, buttons: 0})

	// Motion before wheel/key/text/delta flushes strictly before them.
	q.push(inputEvent{kind: inputPointer, x: 70, y: 80, buttons: 0})
	q.push(inputEvent{kind: inputPointer, x: 75, y: 85, buttons: 0})
	q.push(inputEvent{kind: inputWheel, x: 0, y: 120})
	q.push(inputEvent{kind: inputPointer, x: 90, y: 95, buttons: 0})
	q.push(inputEvent{kind: inputKey, usage: 0x04, down: true})
	q.push(inputEvent{kind: inputText, text: "hi"})
	// Consecutive deltas with same buttons sum together.
	q.push(inputEvent{kind: inputPointerDelta, x: 3, y: -2, buttons: 0})
	q.push(inputEvent{kind: inputPointerDelta, x: 4, y: 5, buttons: 0})
	q.push(inputEvent{kind: inputPointerDelta, x: 1, y: 0, buttons: ButtonRight})

	close(inj.gate)
	q.close()

	want := []string{
		"ptr 1,1 0",
		"ptr 30,40 0",
		"ptr 30,40 1",
		"ptr 50,60 1",
		"ptr 50,60 0",
		"ptr 75,85 0",
		"wheel 0,120",
		"ptr 90,95 0",
		"key 0x4 true",
		"text hi",
		"delta 7,3 0",
		"delta 1,0 2",
	}
	inj.mu.Lock()
	got := append([]string(nil), inj.events...)
	inj.mu.Unlock()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events:\n got %v\nwant %v", got, want)
	}
}

// failingTyper types what its layout has, ASCII.
type failingTyper struct{ blockingInjector }

func (f *failingTyper) TypeText(t string) error {
	f.Text(t)
	if t != "ok" {
		return errors.New("left out")
	}
	return nil
}

func TestInputQueueText(t *testing.T) {
	inj := &failingTyper{blockingInjector{started: make(chan struct{}), gate: make(chan struct{})}}
	var errs []error
	q := newInputQueue(inj, nil, func(err error) { errs = append(errs, err) })
	q.push(inputEvent{kind: inputText, text: "ok"})
	<-inj.started
	// Texts that wait join, up to a size and never across a key.
	for _, s := range []string{"你", "好", "吗"} {
		q.push(inputEvent{kind: inputText, text: s})
	}
	q.push(inputEvent{kind: inputKey, usage: 0x28, down: true})
	long := strings.Repeat("x", maxQueuedText)
	q.push(inputEvent{kind: inputText, text: long})
	q.push(inputEvent{kind: inputText, text: "y"})
	close(inj.gate)
	q.close()
	want := []string{"text ok", "text 你好吗", "key 0x28 true", "text " + long, "text y"}
	if !reflect.DeepEqual(inj.events, want) {
		t.Errorf("events %.200q, want %.200q", inj.events, want)
	}
	if len(errs) != 3 {
		t.Errorf("heard %d errors, want 3", len(errs))
	}
}
