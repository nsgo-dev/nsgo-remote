//go:build unix

package portal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
	"github.com/nsgo-dev/nsgo-remote/internal/dbus/dbustest"
	"github.com/nsgo-dev/nsgo-remote/server"
)

func openPortalClipboard(t *testing.T, p *fakePortal) (*Desktop, server.Clipboard, *dbustest.Bus, dbus.ObjectPath, context.CancelFunc) {
	t.Helper()
	d := p.desktop(filepath.Join(t.TempDir(), "token"))
	cb := d.Clipboard()
	if cb == nil {
		t.Fatal("Clipboard() returned nil")
	}
	if _, ok := cb.ChangeCount(); ok {
		t.Fatal("ChangeCount reported ok before any session started")
	}
	if _, err := cb.Read(); !errors.Is(err, server.ErrClipboardUnavailable) {
		t.Fatalf("Read before session returned %v, want ErrClipboardUnavailable", err)
	}
	if err := cb.Write(server.ClipboardContent{Text: "hi"}); !errors.Is(err, server.ErrClipboardUnavailable) {
		t.Fatalf("Write before session returned %v, want ErrClipboardUnavailable", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go d.Capturer().Next(ctx)
	s := <-p.opened
	t.Cleanup(func() {
		cancel()
		<-s.closed
	})
	p.mu.Lock()
	bus := p.buses[len(p.buses)-1]
	p.mu.Unlock()
	starts := p.called("Start")
	handle := starts[len(starts)-1].Body[0].(dbus.ObjectPath)
	return d, cb, bus, handle, cancel
}

func TestClipboardRead(t *testing.T) {
	p := newFakePortal(t)
	_, cb, bus, handle, _ := openPortalClipboard(t, p)

	// RequestClipboard must run before Start.
	members := p.members()
	reqIdx := slices.Index(members, "RequestClipboard")
	startIdx := slices.Index(members, "Start")
	if reqIdx < 0 || startIdx < 0 || reqIdx > startIdx {
		t.Fatalf("call order %v: want RequestClipboard before Start", members)
	}

	eventually(t, "clipboard to become available", func() bool {
		_, ok := cb.ChangeCount()
		return ok
	})
	count0, _ := cb.ChangeCount()

	// Text selection from another app.
	p.mu.Lock()
	p.selData["text/plain;charset=utf-8"] = []byte("hello, gnome")
	p.mu.Unlock()
	if err := bus.Emit(objectPath, clipboardIface, "SelectionOwnerChanged", "oa{sv}", handle, map[string]any{
		"session_is_owner": dbus.MakeVariant(false),
		"mime_types":       dbus.MakeVariant([]string{"text/plain;charset=utf-8"}),
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "change count after text owner change", func() bool {
		n, ok := cb.ChangeCount()
		return ok && n > count0
	})
	got, err := cb.Read()
	if err != nil {
		t.Fatalf("Read text: %v", err)
	}
	if got.Text != "hello, gnome" || len(got.PNG) != 0 || len(got.Files) != 0 {
		t.Fatalf("Read text = %+v", got)
	}

	// PNG + text selection, including tuple-wrapped (as) mime_types.
	count1, _ := cb.ChangeCount()
	png := []byte{0x89, 'P', 'N', 'G', 1, 2, 3}
	p.mu.Lock()
	p.selData["text/plain"] = []byte("caption")
	p.selData["image/png"] = png
	p.mu.Unlock()
	if err := bus.Emit(objectPath, clipboardIface, "SelectionOwnerChanged", "oa{sv}", handle, map[string]any{
		"session_is_owner": dbus.MakeVariant(false),
		"mime_types":       dbus.Variant{Sig: "(as)", Value: []any{[]string{"text/plain", "image/png"}}},
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "change count after image owner change", func() bool {
		n, ok := cb.ChangeCount()
		return ok && n > count1
	})
	got, err = cb.Read()
	if err != nil {
		t.Fatalf("Read image: %v", err)
	}
	if got.Text != "caption" || !bytes.Equal(got.PNG, png) {
		t.Fatalf("Read image = %+v", got)
	}

	// File list skips PNG, comments, non-file URLs and trims trailing slashes.
	count2, _ := cb.ChangeCount()
	p.mu.Lock()
	p.selData["text/uri-list"] = []byte("# comment\r\nfile:///tmp/a%20b.txt\r\nfile://localhost/tmp/dir/\r\nhttps://example.com/x\r\n")
	p.mu.Unlock()
	if err := bus.Emit(objectPath, clipboardIface, "SelectionOwnerChanged", "oa{sv}", handle, map[string]any{
		"session_is_owner": dbus.MakeVariant(false),
		"mime_types":       dbus.MakeVariant([]string{"text/uri-list", "image/png"}),
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "change count after files owner change", func() bool {
		n, ok := cb.ChangeCount()
		return ok && n > count2
	})
	got, err = cb.Read()
	if err != nil {
		t.Fatalf("Read files: %v", err)
	}
	wantFiles := []string{"/tmp/a b.txt", "/tmp/dir"}
	if !slices.Equal(got.Files, wantFiles) || len(got.PNG) != 0 {
		t.Fatalf("Read files = %+v, want %v", got, wantFiles)
	}
}

func TestClipboardWriteAndTransfer(t *testing.T) {
	p := newFakePortal(t)
	_, cb, bus, handle, _ := openPortalClipboard(t, p)

	eventually(t, "clipboard to become available", func() bool {
		_, ok := cb.ChangeCount()
		return ok
	})
	before, _ := cb.ChangeCount()

	if err := cb.Write(server.ClipboardContent{Text: "from client"}); err != nil {
		t.Fatalf("Write text: %v", err)
	}
	after, ok := cb.ChangeCount()
	if !ok || after != before+1 {
		t.Fatalf("ChangeCount after Write = %d (%v), want %d", after, ok, before+1)
	}
	sets := p.called("SetSelection")
	if len(sets) != 1 {
		t.Fatalf("SetSelection calls = %d, want 1", len(sets))
	}
	mimes := parseStrings(option(sets[0], "mime_types"))
	if !slices.Contains(mimes, "text/plain;charset=utf-8") {
		t.Fatalf("SetSelection mime_types = %v", mimes)
	}

	// Owner change naming this session must not bump ChangeCount so server
	// clipboard sync does not echo its own write back.
	if err := bus.Emit(objectPath, clipboardIface, "SelectionOwnerChanged", "oa{sv}", handle, map[string]any{
		"session_is_owner": dbus.MakeVariant(true),
		"mime_types":       dbus.MakeVariant(mimes),
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if n, _ := cb.ChangeCount(); n != after {
		t.Fatalf("session_is_owner=true bumped ChangeCount from %d to %d", after, n)
	}
	if got, err := cb.Read(); err != nil || got.Text != "from client" {
		t.Fatalf("Read own selection = %+v, %v", got, err)
	}

	// Portal requests our text payload via SelectionTransfer.
	if err := bus.Emit(objectPath, clipboardIface, "SelectionTransfer", "osu", handle, "text/plain;charset=utf-8", uint32(7)); err != nil {
		t.Fatal(err)
	}
	ev := <-p.writeDone
	if ev.serial != 7 || !ev.success || string(ev.data) != "from client" {
		t.Fatalf("text transfer = %+v", ev)
	}

	// Unknown MIME type reports failure promptly via SelectionWriteDone(false).
	if err := bus.Emit(objectPath, clipboardIface, "SelectionTransfer", "osu", handle, "application/pdf", uint32(8)); err != nil {
		t.Fatal(err)
	}
	ev = <-p.writeDone
	if ev.serial != 8 || ev.success {
		t.Fatalf("unknown mime transfer = %+v, want success=false", ev)
	}

	// PNG + files transfers.
	png := []byte{0x89, 'P', 'N', 'G', 9, 8}
	if err := cb.Write(server.ClipboardContent{PNG: png}); err != nil {
		t.Fatalf("Write png: %v", err)
	}
	if err := bus.Emit(objectPath, clipboardIface, "SelectionTransfer", "osu", handle, "image/png", uint32(9)); err != nil {
		t.Fatal(err)
	}
	ev = <-p.writeDone
	if ev.serial != 9 || !ev.success || !bytes.Equal(ev.data, png) {
		t.Fatalf("png transfer = %+v", ev)
	}

	if err := cb.Write(server.ClipboardContent{Files: []string{"/tmp/hello world.txt"}}); err != nil {
		t.Fatalf("Write files: %v", err)
	}
	if err := bus.Emit(objectPath, clipboardIface, "SelectionTransfer", "osu", handle, "text/uri-list", uint32(10)); err != nil {
		t.Fatal(err)
	}
	ev = <-p.writeDone
	if ev.serial != 10 || !ev.success || string(ev.data) != "file:///tmp/hello%20world.txt\r\n" {
		t.Fatalf("uri-list transfer = %+v (%q)", ev, string(ev.data))
	}
	if err := bus.Emit(objectPath, clipboardIface, "SelectionTransfer", "osu", handle, "x-special/gnome-copied-files", uint32(11)); err != nil {
		t.Fatal(err)
	}
	ev = <-p.writeDone
	if ev.serial != 11 || !ev.success || string(ev.data) != "copy\nfile:///tmp/hello%20world.txt" {
		t.Fatalf("gnome-copied-files transfer = %+v (%q)", ev, string(ev.data))
	}
}

func TestClipboardUnavailableAndDisabled(t *testing.T) {
	t.Run("portal lacks Clipboard interface", func(t *testing.T) {
		p := newFakePortal(t)
		p.clipboardVersion = 0
		p.clipboardEnabled = false
		d := p.desktop(filepath.Join(t.TempDir(), "token"))
		if d.Clipboard() != nil {
			t.Fatal("Clipboard() should be nil when portal lacks org.freedesktop.portal.Clipboard")
		}
		ctx, cancel := context.WithCancel(context.Background())
		go d.Capturer().Next(ctx)
		s := <-p.opened
		if len(p.called("RequestClipboard")) != 0 {
			t.Fatal("RequestClipboard called without Clipboard interface")
		}
		cancel()
		<-s.closed
	})

	t.Run("Start returns clipboard_enabled false", func(t *testing.T) {
		p := newFakePortal(t)
		p.clipboardEnabled = false
		_, cb, _, _, _ := openPortalClipboard(t, p)
		if len(p.called("RequestClipboard")) != 1 {
			t.Fatalf("RequestClipboard calls = %d, want 1", len(p.called("RequestClipboard")))
		}
		if _, ok := cb.ChangeCount(); ok {
			t.Fatal("ChangeCount ok = true when clipboard_enabled is false")
		}
		if _, err := cb.Read(); !errors.Is(err, server.ErrClipboardUnavailable) {
			t.Fatalf("Read = %v, want ErrClipboardUnavailable", err)
		}
		if err := cb.Write(server.ClipboardContent{Text: "x"}); !errors.Is(err, server.ErrClipboardUnavailable) {
			t.Fatalf("Write = %v, want ErrClipboardUnavailable", err)
		}
	})

	t.Run("RequestClipboard returns D-Bus error", func(t *testing.T) {
		p := newFakePortal(t)
		p.requestClipErr = &dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied", Message: "denied"}
		_, cb, _, _, _ := openPortalClipboard(t, p)
		if _, ok := cb.ChangeCount(); ok {
			t.Fatal("ChangeCount ok = true after RequestClipboard failed")
		}
	})
}

func TestClipboardCloseUnblocksFD(t *testing.T) {
	p := newFakePortal(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	started := make(chan struct{}, 1)
	p.selReadHook = func(mime string) (int, error) {
		fd, derr := syscall.Dup(int(r.Fd()))
		started <- struct{}{}
		return fd, derr
	}

	_, cb, bus, handle, cancel := openPortalClipboard(t, p)
	eventually(t, "clipboard to become available", func() bool {
		_, ok := cb.ChangeCount()
		return ok
	})
	before, _ := cb.ChangeCount()
	if err := bus.Emit(objectPath, clipboardIface, "SelectionOwnerChanged", "oa{sv}", handle, map[string]any{
		"session_is_owner": dbus.MakeVariant(false),
		"mime_types":       dbus.MakeVariant([]string{"text/plain;charset=utf-8"}),
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "change count", func() bool {
		n, ok := cb.ChangeCount()
		return ok && n > before
	})

	done := make(chan error, 1)
	go func() {
		_, rerr := cb.Read()
		done <- rerr
	}()
	<-started
	// Closing the session must unblock the stalled SelectionRead FD promptly.
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, server.ErrClipboardUnavailable) {
			t.Fatalf("Read after close = %v, want ErrClipboardUnavailable", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Read blocked after portal session closed")
	}
}
