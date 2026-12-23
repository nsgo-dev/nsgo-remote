//go:build unix

package portal

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// The MIME types a selection is read as and offered in, most wanted first.
var (
	textTypes = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain", "STRING", "TEXT"}
	fileTypes = []string{"text/uri-list", "x-special/gnome-copied-files"}
)

const pngType = "image/png"

// maxClipboardRead bounds what one MIME type is read as, within what a
// session's message carries.
const maxClipboardRead = 48 << 20

// clipboardTimeout bounds waiting on the portal or selection peer.
var clipboardTimeout = 2 * time.Second

// clipboard implements server.Clipboard through the desktop's active portal
// session.
type clipboard struct{ d *Desktop }

func (c *clipboard) ChangeCount() (int64, bool) {
	s := c.d.current()
	if s == nil {
		return 0, false
	}
	s.clipMu.Lock()
	enabled := s.clipEnabled
	s.clipMu.Unlock()
	if !enabled {
		return 0, false
	}
	return c.d.clipCount.Load(), true
}

func (c *clipboard) Read() (server.ClipboardContent, error) {
	s := c.d.current()
	if s == nil {
		return server.ClipboardContent{}, server.ErrClipboardUnavailable
	}
	return s.readClipboard()
}

func (c *clipboard) Write(content server.ClipboardContent) error {
	s := c.d.current()
	if s == nil {
		return server.ErrClipboardUnavailable
	}
	return s.writeClipboard(content)
}

// requestClipboard asks the portal to enable clipboard access on s before
// RemoteDesktop.Start and subscribes to its signals so none emitted right
// after Start are missed. It degrades gracefully when the portal declines.
func (s *session) requestClipboard(ctx context.Context) bool {
	if _, err := s.conn.Call(ctx, busName, objectPath, clipboardIface, "RequestClipboard", "oa{sv}", s.handle, map[string]any{}); err != nil {
		return false
	}
	ownerCh, stopOwner, err := s.conn.Subscribe(ctx, dbus.Match{
		Sender: busName, Path: objectPath, Interface: clipboardIface, Member: "SelectionOwnerChanged",
	})
	if err != nil {
		return false
	}
	transferCh, stopTransfer, err := s.conn.Subscribe(ctx, dbus.Match{
		Sender: busName, Path: objectPath, Interface: clipboardIface, Member: "SelectionTransfer",
	})
	if err != nil {
		stopOwner()
		return false
	}
	s.clipMu.Lock()
	s.ownerCh, s.transferCh = ownerCh, transferCh
	s.stopOwner, s.stopTransfer = stopOwner, stopTransfer
	s.clipMu.Unlock()
	return true
}

// enableClipboard marks the clipboard active on s and starts dispatching
// portal clipboard signals until the session ends.
func (s *session) enableClipboard() {
	s.clipMu.Lock()
	s.clipEnabled = true
	ownerCh, transferCh := s.ownerCh, s.transferCh
	s.clipMu.Unlock()
	go s.runClipboard(ownerCh, transferCh)
}

// stopClipboard disables clipboard access and removes signal subscriptions.
func (s *session) stopClipboard() {
	s.clipMu.Lock()
	s.clipEnabled = false
	stopOwner, stopTransfer := s.stopOwner, s.stopTransfer
	s.stopOwner, s.stopTransfer = nil, nil
	s.ownerCh, s.transferCh = nil, nil
	s.clipOffers = nil
	s.clipMu.Unlock()
	if stopOwner != nil {
		stopOwner()
	}
	if stopTransfer != nil {
		stopTransfer()
	}
}

func (s *session) runClipboard(ownerCh, transferCh <-chan *dbus.Message) {
	defer s.stopClipboard()
	for ownerCh != nil || transferCh != nil {
		select {
		case <-s.done:
			return
		case m, ok := <-ownerCh:
			if !ok {
				ownerCh = nil
				continue
			}
			s.onOwnerChanged(m)
		case m, ok := <-transferCh:
			if !ok {
				transferCh = nil
				continue
			}
			s.onTransfer(m)
		}
	}
}

func (s *session) onOwnerChanged(m *dbus.Message) {
	if len(m.Body) < 2 {
		return
	}
	handle, ok := m.Body[0].(dbus.ObjectPath)
	if !ok || handle != s.handle {
		return
	}
	opts, _ := m.Body[1].(map[string]any)
	isOwner, _ := value(opts, "session_is_owner").(bool)
	mimes := parseStrings(value(opts, "mime_types"))
	s.clipMu.Lock()
	if isOwner {
		s.clipOwner = true
		s.clipMu.Unlock()
		return
	}
	s.clipGen++
	s.clipOwner = false
	s.clipTypes = mimes
	s.clipOffers = nil
	s.clipOwn = server.ClipboardContent{}
	s.clipMu.Unlock()
	s.d.clipCount.Add(1)
}

func (s *session) onTransfer(m *dbus.Message) {
	if len(m.Body) < 3 {
		return
	}
	handle, ok := m.Body[0].(dbus.ObjectPath)
	if !ok || handle != s.handle {
		return
	}
	mime, _ := m.Body[1].(string)
	serial, ok := m.Body[2].(uint32)
	if !ok {
		return
	}
	// Serve the transfer off the signal loop so a slow reader never blocks
	// owner changes or other transfers.
	go s.serveTransfer(mime, serial)
}

func (s *session) serveTransfer(mime string, serial uint32) {
	s.clipMu.Lock()
	enabled := s.clipEnabled
	data, ok := s.clipOffers[mime]
	s.clipMu.Unlock()
	if !enabled {
		return
	}
	ctx, cancel := context.WithTimeout(s.sessionCtx, clipboardTimeout)
	defer cancel()
	if !ok {
		s.writeDone(serial, false)
		return
	}
	reply, err := s.conn.Call(ctx, busName, objectPath, clipboardIface, "SelectionWrite", "ou", s.handle, serial)
	if err != nil {
		return
	}
	if len(reply.Body) != 1 {
		s.writeDone(serial, false)
		return
	}
	fd, ok := reply.Body[0].(dbus.UnixFD)
	if !ok {
		s.writeDone(serial, false)
		return
	}
	writeErr := writeFD(ctx, int(fd), data)
	s.writeDone(serial, writeErr == nil)
}

func (s *session) writeDone(serial uint32, success bool) {
	if s.sessionCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.sessionCtx, clipboardTimeout)
	defer cancel()
	_, _ = s.conn.Call(ctx, busName, objectPath, clipboardIface, "SelectionWriteDone", "oub", s.handle, serial, success)
}

func (s *session) readClipboard() (server.ClipboardContent, error) {
	s.clipMu.Lock()
	if !s.clipEnabled {
		s.clipMu.Unlock()
		return server.ClipboardContent{}, server.ErrClipboardUnavailable
	}
	if s.clipOwner {
		own := server.ClipboardContent{
			Text:  s.clipOwn.Text,
			PNG:   slices.Clone(s.clipOwn.PNG),
			Files: slices.Clone(s.clipOwn.Files),
		}
		s.clipMu.Unlock()
		return own, nil
	}
	types := slices.Clone(s.clipTypes)
	s.clipMu.Unlock()

	var c server.ClipboardContent
	if len(types) == 0 {
		return c, nil
	}
	if t := firstOf(types, fileTypes); t != "" {
		data, err := s.readSelection(t)
		if err != nil {
			return c, err
		}
		c.Files = parseFiles(data)
	}
	if t := firstOf(types, textTypes); t != "" {
		data, err := s.readSelection(t)
		if err != nil {
			return c, err
		}
		c.Text = string(data)
	}
	if len(c.Files) == 0 && slices.Contains(types, pngType) {
		data, err := s.readSelection(pngType)
		if err != nil {
			return c, err
		}
		c.PNG = data
	}
	return c, nil
}

func (s *session) readSelection(mime string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(s.sessionCtx, clipboardTimeout)
	defer cancel()
	reply, err := s.conn.Call(ctx, busName, objectPath, clipboardIface, "SelectionRead", "os", s.handle, mime)
	if err != nil {
		if s.sessionCtx.Err() != nil {
			return nil, server.ErrClipboardUnavailable
		}
		return nil, fmt.Errorf("portal: reading clipboard %s: %w", mime, err)
	}
	if len(reply.Body) != 1 {
		return nil, fmt.Errorf("portal: reading clipboard %s: no descriptor", mime)
	}
	fd, ok := reply.Body[0].(dbus.UnixFD)
	if !ok {
		return nil, fmt.Errorf("portal: reading clipboard %s: no descriptor", mime)
	}
	data, err := readFD(ctx, int(fd))
	if err != nil {
		if s.sessionCtx.Err() != nil {
			return nil, server.ErrClipboardUnavailable
		}
		return nil, fmt.Errorf("portal: reading clipboard %s: %w", mime, err)
	}
	return data, nil
}

func (s *session) writeClipboard(c server.ClipboardContent) error {
	offers := map[string][]byte{}
	mimes := []string{}
	switch {
	case len(c.Files) > 0:
		var list, gnome strings.Builder
		gnome.WriteString("copy")
		for _, f := range c.Files {
			u := (&url.URL{Scheme: "file", Path: f}).String()
			list.WriteString(u + "\r\n")
			gnome.WriteString("\n" + u)
		}
		offers["text/uri-list"] = []byte(list.String())
		offers["x-special/gnome-copied-files"] = []byte(gnome.String())
		mimes = append(mimes, "text/uri-list", "x-special/gnome-copied-files")
	default:
		if c.Text != "" {
			for _, t := range textTypes {
				offers[t] = []byte(c.Text)
				mimes = append(mimes, t)
			}
		}
		if len(c.PNG) > 0 {
			offers[pngType] = slices.Clone(c.PNG)
			mimes = append(mimes, pngType)
		}
	}
	own := server.ClipboardContent{
		Text:  c.Text,
		PNG:   slices.Clone(c.PNG),
		Files: slices.Clone(c.Files),
	}

	s.clipMu.Lock()
	if !s.clipEnabled {
		s.clipMu.Unlock()
		return server.ErrClipboardUnavailable
	}
	prevOwner, prevTypes, prevOwn, prevOffers := s.clipOwner, s.clipTypes, s.clipOwn, s.clipOffers
	s.clipGen++
	gen := s.clipGen
	s.clipOwner = true
	s.clipTypes = mimes
	s.clipOwn = own
	s.clipOffers = offers
	s.clipMu.Unlock()

	ctx, cancel := context.WithTimeout(s.sessionCtx, clipboardTimeout)
	defer cancel()
	_, err := s.conn.Call(ctx, busName, objectPath, clipboardIface, "SetSelection", "oa{sv}", s.handle, map[string]any{
		"mime_types": mimes,
	})
	if err != nil {
		s.clipMu.Lock()
		if s.clipGen == gen {
			s.clipOwner, s.clipTypes, s.clipOwn, s.clipOffers = prevOwner, prevTypes, prevOwn, prevOffers
		}
		s.clipMu.Unlock()
		if s.sessionCtx.Err() != nil {
			return server.ErrClipboardUnavailable
		}
		return fmt.Errorf("portal: setting clipboard: %w", err)
	}
	s.d.clipCount.Add(1)
	return nil
}

// readFD reads from a portal-supplied descriptor, honoring ctx cancellation
// and bounding the read size. It always closes fd.
func readFD(ctx context.Context, fd int) ([]byte, error) {
	_ = syscall.SetNonblock(fd, true)
	f := os.NewFile(uintptr(fd), "portal-clipboard-read")
	if dl, ok := ctx.Deadline(); ok {
		_ = f.SetReadDeadline(dl)
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = f.SetReadDeadline(time.Now())
	})
	defer func() {
		if !stop() {
			<-done
		}
		f.Close()
	}()
	data, err := io.ReadAll(io.LimitReader(f, maxClipboardRead+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxClipboardRead {
		return nil, fmt.Errorf("over %d bytes", maxClipboardRead)
	}
	return data, nil
}

// writeFD writes data to a portal-supplied descriptor, honoring ctx
// cancellation, and always closes fd before returning.
func writeFD(ctx context.Context, fd int, data []byte) error {
	_ = syscall.SetNonblock(fd, true)
	f := os.NewFile(uintptr(fd), "portal-clipboard-write")
	if dl, ok := ctx.Deadline(); ok {
		_ = f.SetWriteDeadline(dl)
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = f.SetWriteDeadline(time.Now())
	})
	_, err := f.Write(data)
	if !stop() {
		<-done
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// parseStrings extracts a string slice from a D-Bus as or (as) value.
func parseStrings(v any) []string {
	switch v := v.(type) {
	case []string:
		return slices.Clone(v)
	case []any:
		if len(v) == 1 {
			switch inner := v[0].(type) {
			case []string, []any:
				return parseStrings(inner)
			}
		}
		out := make([]string, 0, len(v))
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func firstOf(offered, want []string) string {
	for _, t := range want {
		if slices.Contains(offered, t) {
			return t
		}
	}
	return ""
}

// parseFiles returns the local paths of a text/uri-list or GNOME's copied
// files, skipping comments, the copy or cut line, and other URLs.
func parseFiles(data []byte) []string {
	var files []string
	for _, line := range strings.FieldsFunc(string(data), func(r rune) bool { return r == '\r' || r == '\n' }) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		u, err := url.Parse(line)
		if err != nil || u.Scheme != "file" || u.Path == "" || (u.Host != "" && u.Host != "localhost") {
			continue
		}
		p := u.Path
		if len(p) > 1 {
			p = strings.TrimRight(p, "/")
			if p == "" {
				p = "/"
			}
		}
		files = append(files, p)
	}
	return files
}
