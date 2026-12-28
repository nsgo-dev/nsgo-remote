//go:build unix

// Package portal serves a desktop through xdg-desktop-portal, as GNOME and
// KDE offer it on Wayland: one RemoteDesktop session with a ScreenCast
// monitor stream per server session, whose PipeWire stream carries the
// picture and the cursor, and whose notifications carry the input. The
// portal's restore token is kept, so the user confirms sharing once.
package portal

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
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
	"github.com/nsgo-dev/nsgo-remote/internal/ibus"
	"github.com/nsgo-dev/nsgo-remote/internal/inject"
	"github.com/nsgo-dev/nsgo-remote/internal/pipewire"
	"github.com/nsgo-dev/nsgo-remote/server"
)

const (
	busName        = "org.freedesktop.portal.Desktop"
	objectPath     = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	remoteDesktop  = "org.freedesktop.portal.RemoteDesktop"
	screenCast     = "org.freedesktop.portal.ScreenCast"
	clipboardIface = "org.freedesktop.portal.Clipboard"
	requestIface   = "org.freedesktop.portal.Request"
	sessionIface   = "org.freedesktop.portal.Session"

	devicesKeyboard = 1
	devicesPointer  = 2
	sourceMonitor   = 1
	cursorEmbedded  = 2
	cursorMetadata  = 4
	// persistUntilRevoked keeps the user's choice until they revoke it.
	persistUntilRevoked = 2
)

// probeTimeout outlasts the stall GNOME may go through for the portal's
// 25-second timeout as a killed server's session closes.
const probeTimeout = 30 * time.Second

// ErrDeclined reports a user who declined to share the desktop.
var ErrDeclined = errors.New("portal: the user declined to share the desktop")

// errNoMonitor reports a portal session started without a monitor's stream.
var errNoMonitor = errors.New("portal: the user shared no monitor")

// stream is a PipeWire stream a session receives.
type stream interface{ Close() }

// eisInput injects input directly over an EIS socket returned by ConnectToEIS.
type eisInput interface {
	PointerMotionAbsolute(x, y float64, frameW, frameH int)
	PointerMotion(dx, dy float64)
	PointerButton(button int32, pressed bool)
	PointerAxisDiscrete(axis uint32, steps int32)
	KeyboardKeycode(code int32, pressed bool)
	// KeyboardKeysym presses the key typing sym in the keyboard's layout; it
	// does nothing where HasKeysym reports the layout has none.
	KeyboardKeysym(sym int32, pressed bool)
	HasKeysym(sym int32) bool
	Close()
}

// Desktop is the desktop portal's remote desktop. Its capturer opens a
// portal session as a server session's first frame is asked for, and closes
// it as that server session ends; the cursor and injector use the session
// open.
type Desktop struct {
	tokenPath string
	dial      func() (*dbus.Conn, error)
	open      func(fd int, node uint32, cursor bool, h pipewire.Handler) (stream, error)
	canEIS    func() bool
	openEIS   func(ctx context.Context, fd int, mappingID string) (eisInput, error)
	typist    typist
	// rdVersion is the RemoteDesktop interface's version; from 2 it keeps
	// the user's choice.
	rdVersion uint32
	// clipboardVersion is the Clipboard interface's version, 0 when absent.
	clipboardVersion uint32
	// cursorMode is how the stream carries the cursor: apart as metadata
	// where the portal offers it, else painted in.
	cursorMode uint32
	// logicalInput scales pointer positions from the picture's pixels to
	// logical units, as KDE's portal takes them, by the scale scale
	// returns, else by the stream's logical size over its first frame's.
	// GNOME's takes the stream's pixels.
	logicalInput bool
	scale        func() float64

	// inputUnused leaves a session opened from now on without EIS until its
	// first input.
	inputUnused atomic.Bool
	// callWait, openWait and answerWait are probeTimeout and the constants of
	// their names but in tests.
	callWait, openWait, answerWait time.Duration

	// typing is held while a run of text is typed, so that a session that
	// closes gives the user's input method back after it, not before.
	typing sync.Mutex
	// startMu is held while a session opens or closes, and guards lost, how
	// many of lostCtx's sessions lost their streams in a row.
	startMu sync.Mutex
	lost    int
	lostCtx context.Context

	mu sync.Mutex
	// unreleased counts the sessions acquired whose release has not ended,
	// and released is closed and replaced as one does.
	unreleased int
	released   chan struct{}
	// watch hears whether the user lets input in.
	watch func(allowed bool)

	cur       *session
	changed   chan struct{}
	inj       server.ReleaseInjector
	clipCount atomic.Int64
}

// New returns the remote desktop of the session bus's desktop portal, or an
// error when it offers no remote desktop with screen casting.
func New(tokenPath string) (*Desktop, error) {
	d := newDesktop(tokenPath, dbus.SessionBus)
	d.open = func(fd int, node uint32, cursor bool, h pipewire.Handler) (stream, error) {
		return pipewire.Open(fd, node, cursor, h)
	}
	d.canEIS = eisAvailable
	d.openEIS = openEIS
	d.typist = ibus.New()
	if err := d.probe(); err != nil {
		return nil, err
	}
	return d, nil
}

func newDesktop(tokenPath string, dial func() (*dbus.Conn, error)) *Desktop {
	return &Desktop{tokenPath: tokenPath, dial: dial, changed: make(chan struct{}), released: make(chan struct{}),
		callWait: probeTimeout, openWait: openWait, answerWait: answerWait,
		typist: ibus.NewDial(func() (*dbus.Conn, error) { return nil, errors.New("portal: no IBus") })}
}

// probe reads what the portal offers.
func (d *Desktop) probe() error {
	conn, err := d.dial()
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	uint := func(iface, name string) (uint32, error) {
		v, err := conn.Property(ctx, busName, objectPath, iface, name)
		if err != nil {
			return 0, fmt.Errorf("portal: the desktop portal offers no %s: %w", iface, err)
		}
		n, ok := v.(uint32)
		if !ok {
			return 0, fmt.Errorf("portal: %s.%s is %T", iface, name, v)
		}
		return n, nil
	}
	if d.rdVersion, err = uint(remoteDesktop, "version"); err != nil {
		return err
	}
	devices, err := uint(remoteDesktop, "AvailableDeviceTypes")
	if err != nil {
		return err
	}
	if devices&(devicesKeyboard|devicesPointer) != devicesKeyboard|devicesPointer {
		return fmt.Errorf("portal: the remote desktop offers devices %#x, not a keyboard and pointer", devices)
	}
	sources, err := uint(screenCast, "AvailableSourceTypes")
	if err != nil {
		return err
	}
	if sources&sourceMonitor == 0 {
		return errors.New("portal: the screen cast offers no monitors")
	}
	if modes, err := uint(screenCast, "AvailableCursorModes"); err == nil {
		switch {
		case modes&cursorMetadata != 0:
			d.cursorMode = cursorMetadata
		case modes&cursorEmbedded != 0:
			d.cursorMode = cursorEmbedded
		}
	}
	if v, err := uint(clipboardIface, "version"); err == nil && v >= 1 {
		d.clipboardVersion = v
	}
	if desktop := os.Getenv("XDG_CURRENT_DESKTOP"); desktop != "" {
		d.logicalInput = !strings.Contains(strings.ToUpper(desktop), "GNOME")
	} else {
		d.logicalInput = !isGNOME(ctx, conn)
	}
	return nil
}

// isGNOME reports whether GNOME owns its session D-Bus names, used when
// XDG_CURRENT_DESKTOP is unset, as in a server started over SSH.
func isGNOME(ctx context.Context, conn *dbus.Conn) bool {
	for _, name := range []string{"org.gnome.Mutter.DisplayConfig", "org.gnome.Shell"} {
		if hasOwner(ctx, conn, name) {
			return true
		}
	}
	return false
}

func hasOwner(ctx context.Context, conn *dbus.Conn, name string) bool {
	r, err := conn.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "NameHasOwner", "s", name)
	if err != nil || len(r.Body) != 1 {
		return false
	}
	owned, _ := r.Body[0].(bool)
	return owned
}

// SetScale sets how to read the shared monitor's scale, for a portal that
// takes logical positions. A session reads it as it starts.
func (d *Desktop) SetScale(scale func() float64) { d.scale = scale }

// Capturer returns the capturer of the shared monitor.
func (d *Desktop) Capturer() server.Capturer { return &capturer{d: d} }

// Cursor returns the cursor sent apart from the picture, or nil when the
// portal paints it into the picture.
func (d *Desktop) Cursor() server.Cursor {
	if d.cursorMode != cursorMetadata {
		return nil
	}
	return &cursor{d: d}
}

// Clipboard returns the clipboard through the desktop portal, or nil when
// the portal does not offer org.freedesktop.portal.Clipboard.
func (d *Desktop) Clipboard() server.Clipboard {
	if d.clipboardVersion == 0 {
		return nil
	}
	return &clipboard{d: d}
}

// Injector returns the injector through the remote desktop, which releases
// what it holds before a session closes.
func (d *Desktop) Injector() server.Injector {
	inj := inject.NewPortal(d)
	d.mu.Lock()
	d.inj, _ = inj.(server.ReleaseInjector)
	d.mu.Unlock()
	return inj
}

// current returns the open session, or nil.
func (d *Desktop) current() *session {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cur
}

// set makes s the open session, waking those waiting for a change.
func (d *Desktop) set(s *session) {
	d.mu.Lock()
	d.cur = s
	close(d.changed)
	d.changed = make(chan struct{})
	d.mu.Unlock()
}

// wait returns the open session, waiting for one until ctx is done.
func (d *Desktop) wait(ctx context.Context) (*session, error) {
	for {
		d.mu.Lock()
		s, changed := d.cur, d.changed
		d.mu.Unlock()
		if s != nil {
			return s, nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// acquire returns the session of the server session ctx belongs to,
// opening one unless it is open, and closing one another server session
// left. The session closes once ctx is done.
func (d *Desktop) acquire(ctx context.Context) (*session, error) {
	d.startMu.Lock()
	defer d.startMu.Unlock()
	if s := d.current(); s != nil {
		if s.ctx == ctx {
			return s, nil
		}
		d.release(s)
	}
	s, err := d.start(ctx)
	if err != nil {
		return nil, err
	}
	d.set(s)
	d.mu.Lock()
	d.unreleased++
	d.mu.Unlock()
	go func() {
		<-ctx.Done()
		d.startMu.Lock()
		d.release(s)
		d.startMu.Unlock()
		d.mu.Lock()
		d.unreleased--
		close(d.released)
		d.released = make(chan struct{})
		d.mu.Unlock()
	}()
	return s, nil
}

// settle waits until every session is released, once their contexts are done,
// or until ctx is.
func (d *Desktop) settle(ctx context.Context) error {
	for {
		d.mu.Lock()
		n, released := d.unreleased, d.released
		d.mu.Unlock()
		if n == 0 {
			return nil
		}
		select {
		case <-released:
		case <-ctx.Done():
			return errors.New("portal: the desktop did not let go of the session in time")
		}
	}
}

// WatchInput has f, in place of the last one, hear whether the user lets input
// in, as each session's first picture comes and not before: a display that f
// has change its mode takes the stream from a session that still opens it.
func (d *Desktop) WatchInput(f func(allowed bool)) {
	d.mu.Lock()
	d.watch = f
	d.mu.Unlock()
}

func (d *Desktop) allowInput(allowed bool) {
	d.mu.Lock()
	f := d.watch
	d.mu.Unlock()
	if f != nil {
		f(allowed)
	}
}

// restart releases s, whose stream was lost with why, so that the next acquire
// opens a fresh portal session, as needed when Mutter destroys its PipeWire
// stream on a monitor mode change. It fails once too many are lost in a row.
func (d *Desktop) restart(s *session, why error) error {
	s.mu.Lock()
	pictured := s.pictured
	s.mu.Unlock()
	d.startMu.Lock()
	d.release(s)
	if s.ctx != d.lostCtx || pictured {
		d.lostCtx, d.lost = s.ctx, 0
	}
	d.lost++
	n := d.lost
	d.startMu.Unlock()
	if n > maxRestarts {
		return fmt.Errorf("portal: the desktop sends no picture: %w", why)
	}
	select {
	case <-time.After(time.Duration(n-1) * restartPause):
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// release lets go of the input s holds and closes it, unless it closed.
// d.startMu is held.
func (d *Desktop) release(s *session) {
	if d.current() != s {
		return
	}
	d.mu.Lock()
	inj := d.inj
	d.mu.Unlock()
	if inj != nil {
		inj.ReleaseAll()
	}
	d.set(nil)
	d.typing.Lock()
	d.typist.Release()
	d.typing.Unlock()
	s.close()
}

// start opens a session with the saved restore token. GNOME restores a
// choice without a monitor, or whose monitor is gone, as a session without a
// stream, and never asks the user; start then drops the token and opens
// another session without it, once, so the portal shows its dialog.
func (d *Desktop) start(ctx context.Context) (*session, error) {
	restore := ""
	if d.rdVersion >= 2 {
		restore = d.restoreToken()
	}
	s, err := d.startSession(ctx, restore)
	if restore != "" && errors.Is(err, errNoMonitor) {
		os.Remove(d.tokenPath)
		s, err = d.startSession(ctx, "")
	}
	return s, err
}

// startSession opens a session: it asks for the keyboard and pointer,
// keeping the choice with the restore token, if any, and for one monitor,
// then starts it, which shows the user the portal's dialog unless the token
// restores their choice, and receives its PipeWire stream. A session that
// fails, or whose ctx ends while it opens, is closed.
func (d *Desktop) startSession(ctx context.Context, restore string) (_ *session, err error) {
	conn, err := d.dial()
	if err != nil {
		return nil, err
	}
	s := newSession(d, ctx, conn)
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	res, err := s.request(ctx, remoteDesktop, "CreateSession", "a{sv}", map[string]any{
		"session_handle_token": token(),
	})
	if err != nil {
		return nil, err
	}
	switch h := value(res, "session_handle").(type) {
	case string:
		s.handle = dbus.ObjectPath(h)
	case dbus.ObjectPath:
		s.handle = h
	}
	if s.handle == "" {
		return nil, errors.New("portal: the portal created a session without a handle")
	}
	if err := s.watchClosed(ctx); err != nil {
		return nil, err
	}

	devices := map[string]any{"types": uint32(devicesKeyboard | devicesPointer)}
	if d.rdVersion >= 2 {
		devices["persist_mode"] = uint32(persistUntilRevoked)
		if restore != "" {
			devices["restore_token"] = restore
		}
	}
	if _, err := s.request(ctx, remoteDesktop, "SelectDevices", "oa{sv}", s.handle, devices); err != nil {
		return nil, err
	}
	sources := map[string]any{"types": uint32(sourceMonitor), "multiple": false}
	if d.cursorMode != 0 {
		sources["cursor_mode"] = d.cursorMode
	}
	if _, err := s.request(ctx, screenCast, "SelectSources", "oa{sv}", s.handle, sources); err != nil {
		return nil, err
	}
	clipRequested := d.clipboardVersion > 0 && s.requestClipboard(ctx)
	if res, err = s.request(ctx, remoteDesktop, "Start", "osa{sv}", s.handle, "", map[string]any{}); err != nil {
		return nil, err
	}
	if enabled, _ := value(res, "clipboard_enabled").(bool); clipRequested && enabled {
		s.enableClipboard()
	} else if clipRequested {
		s.stopClipboard()
	}
	streams, _ := value(res, "streams").([]any)
	if len(streams) == 0 {
		return nil, errNoMonitor
	}
	// A token saved without a monitor would restore none each time.
	if t, ok := value(res, "restore_token").(string); ok && t != "" {
		d.saveRestoreToken(t)
	}
	// GNOME starts a session the user shares without remote interaction as
	// one with no devices.
	devs, known := value(res, "devices").(uint32)
	s.viewOnly = known && devs&(devicesKeyboard|devicesPointer) == 0
	first, _ := streams[0].([]any)
	if len(first) != 2 {
		return nil, errors.New("portal: the portal described its stream wrongly")
	}
	s.node, _ = first[0].(uint32)
	if d.logicalInput && d.scale != nil {
		if scale := d.scale(); scale > 0 {
			s.factor = 1 / scale
		}
	}
	props, _ := first[1].(map[string]any)
	if size, ok := value(props, "size").([]any); ok && len(size) == 2 {
		w, _ := size[0].(int32)
		h, _ := size[1].(int32)
		s.size = [2]int{int(w), int(h)}
	}
	s.mappingID, _ = value(props, "mapping_id").(string)
	if !d.inputUnused.Load() {
		s.connectInput(ctx)
	}

	octx, cancel := context.WithTimeoutCause(ctx, d.openWait, errNoAnswer)
	defer cancel()
	reply, err := s.call(octx, objectPath, screenCast, "OpenPipeWireRemote", "oa{sv}", s.handle, map[string]any{})
	if err != nil {
		return nil, fmt.Errorf("portal: opening PipeWire: %w", err)
	}
	fd, ok := reply.Body[0].(dbus.UnixFD)
	if !ok || len(reply.Body) != 1 {
		return nil, errors.New("portal: the portal passed no PipeWire remote")
	}
	st, err := d.open(int(fd), s.node, d.cursorMode == cursorMetadata, pipewire.Handler{
		Frame: s.frame, Cursor: s.cursorMeta, End: s.end,
	})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.stream = st
	s.mu.Unlock()
	return s, nil
}

// restoreToken returns the saved restore token, or "".
func (d *Desktop) restoreToken() string {
	data, err := os.ReadFile(d.tokenPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// saveRestoreToken saves the token the next session restores the user's
// choice with; each token works once.
func (d *Desktop) saveRestoreToken(t string) error {
	if err := os.MkdirAll(filepath.Dir(d.tokenPath), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(d.tokenPath), filepath.Base(d.tokenPath)+".*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(t)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), d.tokenPath)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// token returns a fresh handle token.
func token() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "nsgo_remote_" + hex.EncodeToString(b)
}

// value returns the value of a variant in a dictionary of them.
func value(m map[string]any, key string) any {
	if v, ok := m[key].(dbus.Variant); ok {
		return v.Value
	}
	return m[key]
}

// The RemoteDesktop notifications, sent through the open session: over EIS
// when ConnectToEIS succeeded, else through the portal's D-Bus methods.

func (d *Desktop) PointerMotionAbsolute(x, y float64) {
	if s := d.current(); s != nil {
		if eis, fw, fh := s.inputWithSize(); eis != nil {
			eis.PointerMotionAbsolute(x, y, fw, fh)
			return
		}
		x, y = s.toStream(x, y)
		s.notify("NotifyPointerMotionAbsolute", "udd", s.node, x, y)
	}
}

func (d *Desktop) PointerMotion(dx, dy float64) {
	if s := d.current(); s != nil {
		if eis := s.input(); eis != nil {
			eis.PointerMotion(dx, dy)
			return
		}
		s.notify("NotifyPointerMotion", "dd", dx, dy)
	}
}

func (d *Desktop) PointerButton(button int32, pressed bool) {
	if s := d.current(); s != nil {
		if eis := s.input(); eis != nil {
			eis.PointerButton(button, pressed)
			return
		}
		s.notify("NotifyPointerButton", "iu", button, state(pressed))
	}
}

func (d *Desktop) PointerAxisDiscrete(axis uint32, steps int32) {
	if s := d.current(); s != nil {
		if eis := s.input(); eis != nil {
			eis.PointerAxisDiscrete(axis, steps)
			return
		}
		s.notify("NotifyPointerAxisDiscrete", "ui", axis, steps)
	}
}

func (d *Desktop) KeyboardKeycode(code int32, pressed bool) {
	if s := d.current(); s != nil {
		d.typist.Release()
		s.keycode(code, pressed)
	}
}

func (s *session) keycode(code int32, pressed bool) {
	defer func() { s.lastKey.Store(time.Now().UnixNano()) }()
	if eis := s.input(); eis != nil {
		eis.KeyboardKeycode(code, pressed)
		return
	}
	s.notify("NotifyKeyboardKeycode", "iu", code, state(pressed))
}

func (s *session) keysym(sym int32, pressed bool) {
	defer func() { s.lastKey.Store(time.Now().UnixNano()) }()
	if eis := s.input(); eis != nil {
		eis.KeyboardKeysym(sym, pressed)
		return
	}
	s.notify("NotifyKeyboardKeysym", "iu", sym, state(pressed))
}

func state(pressed bool) uint32 {
	if pressed {
		return 1
	}
	return 0
}
