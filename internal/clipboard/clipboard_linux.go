//go:build linux && !android

package clipboard

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wayland"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// Requests and events of ext-data-control and wlr-data-control, which share
// their layout.
const (
	managerCreateDataSource = 0
	managerGetDataDevice    = 1

	deviceSetSelection = 0
	deviceDataOffer    = 0 // event
	deviceSelection    = 1 // event
	deviceFinished     = 2 // event
	devicePrimary      = 3 // event

	sourceOffer     = 0
	sourceDestroy   = 1
	sourceSend      = 0 // event
	sourceCancelled = 1 // event

	offerReceive = 0
	offerDestroy = 1
	offerOffer   = 0 // event
)

// The types a selection is read as and offered in, most wanted first.
var (
	textTypes = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain", "STRING", "TEXT"}
	fileTypes = []string{"text/uri-list", "x-special/gnome-copied-files"}
)

const pngType = "image/png"

// maxRead bounds what one selection type is read as, within what a
// session's message carries.
const maxRead = 48 << 20

// readTimeout bounds waiting on the client that owns the selection.
var readTimeout = 2 * time.Second

// dataControl is the Wayland session's clipboard, reached through the data
// control protocol that clipboard managers use, so it needs no window.
type dataControl struct {
	conn    *wayland.Conn
	manager uint32
	device  uint32

	mu     sync.Mutex
	count  int64
	offers map[uint32][]string // offers announced, with their types
	sel    uint32              // the selection's offer, 0 for none
	types  []string            // the selection's types
	// stale holds offers to destroy, which waits for the goroutine that
	// reads, lest a read reach a destroyed offer.
	stale []uint32
	err   error // the connection's failure
}

// New returns the Wayland session's clipboard, through ext-data-control or
// else wlroots' data control, which Hyprland and Sway offer.
func New() (server.Clipboard, error) {
	conn, err := wayland.Connect()
	if err != nil {
		return nil, err
	}
	d, err := open(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	go d.dispatch()
	return d, nil
}

// open binds the data control device of the compositor's first seat on
// conn and waits for its selection.
func open(conn *wayland.Conn) (*dataControl, error) {
	seat, ok := conn.Find("wl_seat")
	if !ok {
		return nil, errors.New("clipboard: the compositor offers no seat")
	}
	manager, ok := conn.Find("ext_data_control_manager_v1")
	if !ok {
		if manager, ok = conn.Find("zwlr_data_control_manager_v1"); !ok {
			return nil, errors.New("clipboard: the compositor offers no data control")
		}
	}
	d := &dataControl{conn: conn, offers: map[uint32][]string{}}
	seatID, _ := conn.Bind(seat, 1, nil)
	d.manager, _ = conn.Bind(manager, 1, nil)
	d.device = conn.NewObject(d.onDevice)
	conn.Request(d.manager, managerGetDataDevice, d.device, seatID)
	// The device announces the current selection at once.
	if err := conn.Roundtrip(); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *dataControl) dispatch() {
	var err error
	for err == nil {
		err = d.conn.Dispatch()
	}
	d.mu.Lock()
	d.err = err
	d.mu.Unlock()
}

func (d *dataControl) onDevice(e *wayland.Event) {
	switch e.Opcode {
	case deviceDataOffer:
		id := e.Uint()
		d.mu.Lock()
		d.offers[id] = nil
		d.mu.Unlock()
		d.conn.Handle(id, func(e *wayland.Event) {
			if e.Opcode == offerOffer {
				t := e.String()
				d.mu.Lock()
				d.offers[id] = append(d.offers[id], t)
				d.mu.Unlock()
			}
		})
	case deviceSelection:
		id := e.Uint()
		d.mu.Lock()
		if d.sel != 0 {
			d.stale = append(d.stale, d.sel)
		}
		d.sel, d.types = id, d.offers[id]
		delete(d.offers, id)
		d.count++
		d.mu.Unlock()
	case devicePrimary:
		// The primary selection is not the clipboard.
		if id := e.Uint(); id != 0 {
			d.mu.Lock()
			delete(d.offers, id)
			d.stale = append(d.stale, id)
			d.mu.Unlock()
		}
	case deviceFinished:
		d.mu.Lock()
		d.err = errors.New("clipboard: the compositor ended the data control device")
		d.mu.Unlock()
	}
}

func (d *dataControl) ChangeCount() (int64, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.count, d.err == nil
}

// clean destroys the offers no longer wanted. Only the goroutine that
// reads calls it.
func (d *dataControl) clean() {
	d.mu.Lock()
	stale := d.stale
	d.stale = nil
	d.mu.Unlock()
	for _, id := range stale {
		d.conn.Handle(id, nil)
		d.conn.Request(id, offerDestroy)
	}
}

func (d *dataControl) Read() (server.ClipboardContent, error) {
	d.clean()
	d.mu.Lock()
	sel, types, err := d.sel, d.types, d.err
	d.mu.Unlock()
	var c server.ClipboardContent
	if err != nil {
		return c, server.ErrClipboardUnavailable
	}
	if sel == 0 {
		return c, nil
	}
	if t := firstOf(types, fileTypes); t != "" {
		data, err := d.receive(sel, t)
		if err != nil {
			return c, err
		}
		c.Files = parseFiles(data)
	}
	if t := firstOf(types, textTypes); t != "" {
		data, err := d.receive(sel, t)
		if err != nil {
			return c, err
		}
		c.Text = string(data)
	}
	if len(c.Files) == 0 && slices.Contains(types, pngType) {
		data, err := d.receive(sel, pngType)
		if err != nil {
			return c, err
		}
		c.PNG = data
	}
	return c, nil
}

// receive reads offer as type t from the client that owns it.
func (d *dataControl) receive(offer uint32, t string) ([]byte, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("clipboard: %w", err)
	}
	defer r.Close()
	err = d.conn.Request(offer, offerReceive, t, wayland.FD(w.Fd()))
	w.Close()
	if err != nil {
		return nil, server.ErrClipboardUnavailable
	}
	r.SetReadDeadline(time.Now().Add(readTimeout))
	data, err := io.ReadAll(io.LimitReader(r, maxRead+1))
	if err != nil {
		return nil, fmt.Errorf("clipboard: reading %s: %w", t, err)
	}
	if len(data) > maxRead {
		return nil, fmt.Errorf("clipboard: %s over %d bytes", t, maxRead)
	}
	return data, nil
}

func (d *dataControl) Write(c server.ClipboardContent) error {
	offers := map[string][]byte{}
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
	default:
		if c.Text != "" {
			for _, t := range textTypes {
				offers[t] = []byte(c.Text)
			}
		}
		if len(c.PNG) > 0 {
			offers[pngType] = c.PNG
		}
	}
	d.clean()
	d.mu.Lock()
	failed := d.err
	d.mu.Unlock()
	if failed != nil {
		return server.ErrClipboardUnavailable
	}
	source := d.conn.NewObject(nil)
	d.conn.Handle(source, func(e *wayland.Event) { d.onSource(source, offers, e) })
	d.conn.Request(d.manager, managerCreateDataSource, source)
	for t := range offers {
		d.conn.Request(source, sourceOffer, t)
	}
	// The source replaced is cancelled, which destroys it.
	d.conn.Request(d.device, deviceSetSelection, source)
	// Wait for the selection to come back, so ChangeCount counts it.
	done := make(chan struct{})
	if err := d.conn.Sync(func() { close(done) }); err != nil {
		return server.ErrClipboardUnavailable
	}
	select {
	case <-done:
	case <-time.After(readTimeout):
	}
	return nil
}

// onSource answers the clients reading source, this end's selection.
func (d *dataControl) onSource(source uint32, offers map[string][]byte, e *wayland.Event) {
	switch e.Opcode {
	case sourceSend:
		t, fd := e.String(), e.FD()
		if fd < 0 {
			return
		}
		f := os.NewFile(uintptr(fd), "clipboard")
		// A slow reader must not hold up the connection's events.
		go func() {
			f.Write(offers[t])
			f.Close()
		}()
	case sourceCancelled:
		d.conn.Request(source, sourceDestroy)
	}
}

// firstOf returns the first of want that offered holds, or "".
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
		files = append(files, trimSlash(u.Path))
	}
	return files
}
