//go:build unix

package ibus

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
	"github.com/nsgo-dev/nsgo-remote/internal/dbus/dbustest"
)

// daemon is IBus's daemon as far as typing needs it, with its quirk: the
// engine in use goes when any connection that offered one does.
type daemon struct {
	t *testing.T

	mu      sync.Mutex
	global  string
	context dbus.ObjectPath
	engines map[string]*dbustest.Bus
	set     []string
	refuse  bool
	got     []string // the texts committed, and the keys left to the field
}

func newDaemon(t *testing.T) (*daemon, *Typist) {
	d := &daemon{t: t, global: "xkb:us::eng", context: "/org/freedesktop/IBus/InputContext_7", engines: map[string]*dbustest.Bus{}}
	ty := NewDial(d.dial)
	t.Cleanup(ty.Release)
	return d, ty
}

func (d *daemon) dial() (*dbus.Conn, error) {
	bus, conn := dbustest.New(d.t)
	bus.Handle("org.freedesktop.DBus.Properties", "Get", func(m *dbus.Message) (string, []any, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if m.Body[1] == "CurrentInputContext" {
			return "v", []any{dbus.Variant{Sig: "o", Value: d.context}}, nil
		}
		if d.global == "" {
			return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.Failed", Message: "No global engine."}
		}
		desc := dbus.Variant{Sig: "(sa{sv}s)", Value: []any{"IBusEngineDesc", none, d.global}}
		return "v", []any{dbus.Variant{Sig: "v", Value: desc}}, nil
	})
	bus.Handle(busIface, "RegisterComponent", func(m *dbus.Message) (string, []any, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.refuse {
			return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
		engines := m.Body[0].(dbus.Variant).Value.([]any)[11].([]any)
		d.engines[engines[0].(dbus.Variant).Value.([]any)[2].(string)] = bus
		go func() {
			<-bus.Done()
			d.mu.Lock()
			defer d.mu.Unlock()
			d.global = ""
		}()
		return "", nil, nil
	})
	bus.Handle(busIface, "SetGlobalEngine", func(m *dbus.Message) (string, []any, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.global = m.Body[0].(string)
		d.set = append(d.set, d.global)
		return "", nil, nil
	})
	return conn, nil
}

func (d *daemon) engine() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.global
}

// mark presses and releases MarkKey as the compositor passes it to the
// engine in use.
func (d *daemon) mark() {
	d.mu.Lock()
	bus := d.engines[d.global]
	d.mu.Unlock()
	if bus == nil {
		d.got = append(d.got, "mark")
		return
	}
	for _, state := range []uint32{0, releaseMask} {
		before := len(bus.Signals(engineIface, "CommitText"))
		m, err := bus.Call(enginePath, engineIface, "ProcessKeyEvent", "uuu", uint32(0), uint32(MarkKey), state)
		if err != nil {
			d.t.Errorf("the mark returned %v", err)
			return
		}
		texts := bus.Signals(engineIface, "CommitText")[before:]
		for _, s := range texts {
			d.got = append(d.got, s.Body[0].(dbus.Variant).Value.([]any)[2].(string))
		}
		// Only the press is the engine's; the release makes the compositor
		// pass the text on.
		if taken := m.Body[0] == true; taken != (state == 0) {
			d.t.Errorf("the engine took the mark of state %#x: %v", state, taken)
		}
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestType(t *testing.T) {
	d, ty := newDaemon(t)
	if ty.Prefers() {
		t.Error("a plain layout's keys should go through IBus")
	}
	long := strings.Repeat("好", maxCommit/3) + "吗"
	for _, s := range []string{"你好", "😀 mixed 你", long} {
		if rest, err := ty.Type(s, d.mark); rest != "" || err != nil {
			t.Fatalf("Type(%.20q) left %.20q, %v", s, rest, err)
		}
	}
	if !ty.Prefers() {
		t.Error("keys should not overtake the text while the engine is in use")
	}
	want := []string{"你好", "😀 mixed 你", long[:maxCommit/3*3], "吗"}
	if strings.Join(d.got, "|") != strings.Join(want, "|") {
		t.Errorf("committed %.60q, want %.60q", d.got, want)
	}
	// One engine served all of them, and the user's comes back by itself,
	// after IBus dropped the one in use with ours.
	eventually(t, "the user's engine", func() bool { return d.engine() == "xkb:us::eng" })
	if len(d.engines) != 1 || len(d.set) != 2 {
		t.Errorf("%d engines, set %v", len(d.engines), d.set)
	}
	if ty.Prefers() {
		t.Error("the engine is still in use")
	}
}

func TestReleaseRestores(t *testing.T) {
	d, ty := newDaemon(t)
	d.global = "libpinyin"
	if !ty.Prefers() {
		t.Error("an input method would compose the keys")
	}
	for range 3 {
		ty.Type("你", d.mark)
		ty.Release()
		if e := d.engine(); e != "libpinyin" {
			t.Fatalf("released to %q", e)
		}
	}
	// The one the user chose meanwhile stays.
	ty.Type("你", d.mark)
	d.mu.Lock()
	d.global = "xkb:de::ger"
	d.mu.Unlock()
	ty.Release()
	if e := d.engine(); e != "xkb:de::ger" {
		t.Errorf("released to %q", e)
	}
	ty.Release()
}

func TestNothingLate(t *testing.T) {
	d, ty := newDaemon(t)
	defer func(v time.Duration) { markTimeout = v }(markTimeout)
	markTimeout = 20 * time.Millisecond
	if rest, err := ty.Type("你好", func() {}); rest != "你好" || !errors.Is(err, ErrNoField) {
		t.Fatalf("a mark that never came left %q, %v", rest, err)
	}
	// The mark comes after all, and must not type what the caller gave up.
	d.mark()
	if len(d.got) != 0 {
		t.Errorf("a late mark committed %q", d.got)
	}
}

func TestNoField(t *testing.T) {
	d, ty := newDaemon(t)
	d.context = "/org/freedesktop/IBus/InputContext_1"
	if rest, err := ty.Type("你", d.mark); rest != "你" || !errors.Is(err, ErrNoField) {
		t.Errorf("without a field Type left %q, %v", rest, err)
	}

	// A daemon without engines, as fcitx5 stands in for one.
	d, ty = newDaemon(t)
	d.refuse = true
	if rest, err := ty.Type("你", d.mark); rest != "你" || err == nil {
		t.Errorf("without engines Type left %q, %v", rest, err)
	}
	if len(d.got) != 0 || len(d.set) != 0 {
		t.Errorf("typed %q and set %v", d.got, d.set)
	}

	// No daemon.
	gone := errors.New("gone")
	ty = NewDial(func() (*dbus.Conn, error) { return nil, gone })
	if rest, err := ty.Type("你", d.mark); rest != "你" || !errors.Is(err, gone) || ty.Prefers() {
		t.Errorf("without IBus Type left %q, %v", rest, err)
	}
}
