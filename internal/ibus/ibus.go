//go:build unix

// Package ibus types text through IBus, the input method framework GNOME
// types with. For a moment it puts an engine of its own in the place of the
// user's and commits the text from there, as an input method commits what it
// composed, so any character reaches any field that takes input methods,
// whatever the keyboard's layout or the user's input method.
package ibus

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
)

const (
	busName     = "org.freedesktop.IBus"
	busPath     = dbus.ObjectPath("/org/freedesktop/IBus")
	busIface    = "org.freedesktop.IBus"
	factoryPath = dbus.ObjectPath("/org/freedesktop/IBus/Factory")
	engineIface = "org.freedesktop.IBus.Engine"
	enginePath  = dbus.ObjectPath("/org/freedesktop/IBus/Engine/NsgoRemote")
	namePrefix  = "nsgo-remote-"

	// releaseMask marks a key's release in ProcessKeyEvent's state.
	releaseMask = 1 << 30
	// maxCommit is the most bytes committed at once; Wayland carries a
	// commit in a message of at most 4096.
	maxCommit = 2000
)

// MarkKey is the evdev code of the key that says where in the input text
// goes, KEY_UNKNOWN, which types nothing in a field that gets it.
const MarkKey = 240

var (
	// callTimeout bounds a call to the daemon.
	callTimeout = 2 * time.Second
	// markTimeout is how long a mark may take to come back. It never comes
	// where no field takes text, which IBus usually says itself.
	markTimeout = 2 * time.Second
	// hold is how long the engine stays after a text, for the next.
	hold = 150 * time.Millisecond
	// settle is how long IBus may take to notice that an engine left, and
	// another process to take its own away.
	settle = time.Second
)

// ErrNoField reports that no field with the focus takes text from an input
// method, as in a game, or that it did not answer in time.
var ErrNoField = errors.New("ibus: no field takes the text")

// Typist types text through the session's IBus daemon. Its methods may be
// called from any goroutine.
type Typist struct {
	dial func() (*dbus.Conn, error)

	// mu serializes the texts and the changes of engine.
	mu sync.Mutex
	// bus asks for engines, and engine offers this one, for as long as it is
	// needed.
	bus     *dbus.Conn
	engine  *dbus.Conn
	name    string
	prev    string // the engine it replaced
	release *time.Timer

	emu sync.Mutex
	// pending is the text the next mark commits, and done hears once it did.
	pending string
	done    chan struct{}
}

// New returns a Typist for this session's IBus, which it finds as it types.
func New() *Typist { return NewDial(dial) }

// NewDial is New with the connection to IBus's bus that dial returns.
func NewDial(dial func() (*dbus.Conn, error)) *Typist { return &Typist{dial: dial} }

// dial connects to the bus whose address the daemon wrote down.
func dial() (*dbus.Conn, error) {
	addr, err := address()
	if err != nil {
		return nil, err
	}
	return dbus.Dial(addr)
}

// address returns the daemon's address as libibus finds it.
func address() (string, error) {
	if a := os.Getenv("IBUS_ADDRESS"); a != "" {
		return a, nil
	}
	file := os.Getenv("IBUS_ADDRESS_FILE")
	if file == "" {
		id, err := os.ReadFile("/etc/machine-id")
		if err != nil {
			if id, err = os.ReadFile("/var/lib/dbus/machine-id"); err != nil {
				return "", fmt.Errorf("ibus: %w", err)
			}
		}
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("ibus: %w", err)
		}
		display := os.Getenv("WAYLAND_DISPLAY")
		if display == "" {
			display = "wayland-0"
		}
		file = filepath.Join(dir, "ibus", "bus", strings.TrimSpace(string(id))+"-unix-"+display)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("ibus: %w", err)
	}
	for line := range strings.Lines(string(data)) {
		if a, ok := strings.CutPrefix(strings.TrimSpace(line), "IBUS_ADDRESS="); ok {
			return a, nil
		}
	}
	return "", errors.New("ibus: the daemon left no address")
}

// Prefers reports whether even text the keyboard has keys for should go
// through Type: while the engine is in use, as fields may take committed text
// before the keys that came ahead of it, and while the user's own input method
// composes, as it would take the keys for its own.
func (t *Typist) Prefers() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connectLocked() != nil {
		return false
	}
	name := t.currentLocked()
	return name != "" && !strings.HasPrefix(name, "xkb:")
}

// Type types text into the field with the focus and returns what it could
// not type. mark presses and releases MarkKey after the keys typed so far:
// the engine commits text as it receives that press, so text keeps its place
// among the keys, and its release makes the compositor pass the text on
// before the next, which would replace it otherwise. Once Type returns, the
// text is on its way to the field, or never will be.
func (t *Typist) Type(text string, mark func()) (rest string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.release != nil {
		t.release.Stop()
	}
	if err := t.activateLocked(); err != nil {
		return text, err
	}
	defer func() { t.release = time.AfterFunc(hold, t.Release) }()
	if t.noFieldLocked() {
		return text, ErrNoField
	}
	for text != "" {
		n := len(text)
		if n > maxCommit {
			for n = maxCommit; !utf8.RuneStart(text[n]); n-- {
			}
		}
		if err := t.commit(text[:n], mark); err != nil {
			return text, err
		}
		text = text[n:]
	}
	return "", nil
}

// commit has the engine commit text at a mark.
func (t *Typist) commit(text string, mark func()) error {
	done := make(chan struct{})
	t.emu.Lock()
	t.pending, t.done = text, done
	t.emu.Unlock()
	mark()
	timer := time.NewTimer(markTimeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
	case <-t.engine.Done():
	}
	// A mark that comes later must find nothing: the caller may type the
	// text another way.
	t.emu.Lock()
	defer t.emu.Unlock()
	if t.done == nil {
		return nil
	}
	t.pending, t.done = "", nil
	return ErrNoField
}

// Release gives the user their input method back, before keys that are for
// it. Type releases it by itself after a moment.
func (t *Typist) Release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.engine != nil {
		t.releaseLocked()
	}
}

// releaseLocked takes the engine away. As any engine leaves, IBus drops the
// one in use, even one the user has chosen meanwhile, so it is set again
// after that.
func (t *Typist) releaseLocked() {
	if t.release != nil {
		t.release.Stop()
	}
	was := t.currentLocked()
	t.engine.Close()
	t.engine = nil
	back := was
	if was == t.name || was == "" {
		back = t.prev
	}
	if back == "" {
		return
	}
	for end := time.Now().Add(settle); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if now := t.currentLocked(); now == "" {
			break
		} else if now != was {
			return
		}
	}
	call(t.bus, "SetGlobalEngine", "s", back)
}

// activateLocked puts the engine in use.
func (t *Typist) activateLocked() error {
	if err := t.connectLocked(); err != nil {
		return err
	}
	now := t.currentLocked()
	if t.engine != nil {
		if now == t.name {
			return nil
		}
		// The user has chosen another meanwhile.
		t.releaseLocked()
		now = t.currentLocked()
	}
	// Another process that serves this desktop gives its engine up soon.
	for end := time.Now().Add(settle); strings.HasPrefix(now, namePrefix) && time.Now().Before(end); now = t.currentLocked() {
		time.Sleep(5 * time.Millisecond)
	}
	if strings.HasPrefix(now, namePrefix) {
		return errors.New("ibus: another process types")
	}
	conn, err := t.dial()
	if err != nil {
		return err
	}
	// IBus finds engines by name, of all processes and of those before.
	b := make([]byte, 6)
	rand.Read(b)
	t.name, t.prev = namePrefix+hex.EncodeToString(b), now
	conn.Serve(func(m *dbus.Message) (string, []any, error) { return t.serve(conn, m) })
	if _, err := call(conn, "RegisterComponent", "v", component(t.name)); err != nil {
		conn.Close()
		return fmt.Errorf("ibus: offering an engine: %w", err)
	}
	t.engine = conn
	if _, err := call(conn, "SetGlobalEngine", "s", t.name); err != nil {
		t.releaseLocked()
		return fmt.Errorf("ibus: using the engine: %w", err)
	}
	return nil
}

// connectLocked connects to the daemon, unless it is connected.
func (t *Typist) connectLocked() error {
	if t.bus != nil {
		select {
		case <-t.bus.Done():
			t.bus = nil
			if t.engine != nil {
				t.engine.Close()
				t.engine = nil
			}
		default:
			return nil
		}
	}
	bus, err := t.dial()
	t.bus = bus
	return err
}

// currentLocked returns the name of the engine in use, "" for none.
func (t *Typist) currentLocked() string {
	v, _ := property(t.bus, "GlobalEngine")
	// An engine's description: its type, attachments, then its name.
	desc, _ := v.([]any)
	if len(desc) < 3 {
		return ""
	}
	name, _ := desc[2].(string)
	return name
}

// noFieldLocked reports whether no field has the focus, when IBus gives the
// engine to a context of its own, the first it made.
func (t *Typist) noFieldLocked() bool {
	v, err := property(t.bus, "CurrentInputContext")
	path, _ := v.(dbus.ObjectPath)
	return err == nil && path == "/org/freedesktop/IBus/InputContext_1"
}

func property(c *dbus.Conn, name string) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	v, err := c.Property(ctx, busName, busPath, busIface, name)
	for {
		inner, ok := v.(dbus.Variant)
		if !ok {
			return v, err
		}
		v = inner.Value
	}
}

func call(c *dbus.Conn, member, sig string, args ...any) (*dbus.Message, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	return c.Call(ctx, busName, busPath, busIface, member, sig, args...)
}

// serve answers the daemon's calls of the factory and the engine.
func (t *Typist) serve(conn *dbus.Conn, m *dbus.Message) (string, []any, error) {
	t.emu.Lock()
	defer t.emu.Unlock()
	switch m.Interface + "." + m.Member {
	case "org.freedesktop.IBus.Factory.CreateEngine":
		return "o", []any{enginePath}, nil
	case engineIface + ".ProcessKeyEvent":
		if len(m.Body) != 3 {
			break
		}
		code, _ := m.Body[1].(uint32)
		state, _ := m.Body[2].(uint32)
		if code != MarkKey || state&releaseMask != 0 {
			return "b", []any{false}, nil
		}
		if t.done != nil {
			conn.Emit(m.Path, engineIface, "CommitText", "v", textOf(t.pending))
			close(t.done)
			t.pending, t.done = "", nil
		}
		return "b", []any{true}, nil
	case "org.freedesktop.DBus.Properties.GetAll":
		return "a{sv}", []any{map[string]dbus.Variant{}}, nil
	case "org.freedesktop.DBus.Properties.Set", "org.freedesktop.IBus.Service.Destroy":
		return "", nil, nil
	default:
		if m.Interface == engineIface {
			return "", nil, nil // what else it hears of the field
		}
	}
	return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Message: "no such method"}
}

// IBus's objects travel as structures of their type's name, attachments and
// fields.

var none = map[string]dbus.Variant{}

func textOf(s string) dbus.Variant {
	attrs := dbus.Variant{Sig: "(sa{sv}av)", Value: []any{"IBusAttrList", none, []any{}}}
	return dbus.Variant{Sig: "(sa{sv}sv)", Value: []any{"IBusText", none, s, attrs}}
}

func component(engine string) dbus.Variant {
	const title = "NSGo Remote"
	desc := dbus.Variant{Sig: "(sa{sv}ssssssssussssssss)", Value: []any{"IBusEngineDesc", none,
		engine, title, "Types what a remote user types", "", "", "", "", "default", uint32(0), "", "", "", "", "", "", "", ""}}
	return dbus.Variant{Sig: "(sa{sv}ssssssssavav)", Value: []any{"IBusComponent", none,
		"org.freedesktop.IBus." + strings.ReplaceAll(engine, "-", "_"), title, "", "", "", "", "", "", []any{}, []any{desc}}}
}
