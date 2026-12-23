//go:build linux && !android

package clipboard

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/x11"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// maxChunk bounds a property this end writes at once; larger data goes in
// chunks by ICCCM's INCR.
const maxChunk = 256 << 10

// incrTimeout is how long a transfer to another client in chunks may wait
// for it to read the last, before it is forgotten.
const incrTimeout = 30 * time.Second

// xClipboard is the X11 display's CLIPBOARD selection, owned through a
// window of its own; XFIXES reports when its owner changes.
type xClipboard struct {
	conn        *x11.Conn
	win         uint32
	ownerChange byte

	clipboard, targets, timestamp, incr, utf8, property uint32

	// rmu lets one read or write wait for events at a time.
	rmu sync.Mutex

	mu    sync.Mutex
	count int64
	// own is what this end owns, nil once another client took it.
	own *owned
	// events, while a read or write waits, takes the events of win.
	events chan x11.Event
	// out are transfers in chunks to other clients, by window and property.
	out map[[2]uint32]*transfer
}

// owned is a selection this end owns: its data and property type for each
// target.
type owned struct {
	time    uint32
	data    map[uint32][]byte
	types   map[uint32]uint32
	content server.ClipboardContent
}

type transfer struct {
	data    []byte
	typ     uint32
	started time.Time
}

// NewX11 returns the X11 display's clipboard.
func NewX11() (server.Clipboard, error) {
	conn, err := x11.Connect()
	if err != nil {
		return nil, err
	}
	c, err := openX11(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func openX11(conn *x11.Conn) (*xClipboard, error) {
	ext, err := conn.Init(x11.XFixes)
	if err != nil {
		return nil, err
	}
	c := &xClipboard{conn: conn, ownerChange: ext.FirstEvent + x11.XFixesSelectionNotify, out: map[[2]uint32]*transfer{}}
	for _, a := range []struct {
		atom *uint32
		name string
	}{
		{&c.clipboard, "CLIPBOARD"}, {&c.targets, "TARGETS"}, {&c.timestamp, "TIMESTAMP"},
		{&c.incr, "INCR"}, {&c.utf8, "UTF8_STRING"}, {&c.property, "NSGO_REMOTE_SELECTION"},
	} {
		if *a.atom, err = conn.Atom(a.name); err != nil {
			return nil, err
		}
	}
	conn.OnEvent(c.onEvent)
	if c.win, err = conn.NewWindow(x11.PropertyChangeMask); err != nil {
		return nil, err
	}
	mask := uint32(x11.SetSelectionOwnerNotifyMask | x11.SelectionWindowDestroyMask | x11.SelectionClientCloseMask)
	if err := conn.SelectSelectionInput(c.win, c.clipboard, mask); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *xClipboard) onEvent(e x11.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch e.Type {
	case c.ownerChange:
		if e.Uint32(12) == c.clipboard {
			c.count++
		}
	case x11.SelectionClear:
		if e.Uint32(8) == c.win && e.Uint32(12) == c.clipboard {
			c.own = nil
		}
	case x11.SelectionRequest:
		c.serve(e.Uint32(4), e.Uint32(12), e.Uint32(16), e.Uint32(20), e.Uint32(24))
	case x11.PropertyNotify:
		window, property, state := e.Uint32(4), e.Uint32(8), e.Uint8(16)
		if window == c.win {
			c.pass(e)
		} else if state == x11.PropertyDelete {
			c.next(window, property)
		}
	case x11.SelectionNotify:
		if e.Uint32(8) == c.win {
			c.pass(e)
		}
	}
}

// pass hands e to the read or write waiting for it. c.mu is held.
func (c *xClipboard) pass(e x11.Event) {
	if c.events != nil {
		select {
		case c.events <- e:
		default:
		}
	}
}

// serve answers another client's request for the selection this end owns,
// putting it into property of requestor. c.mu is held, and the requests it
// sends wait for no reply.
func (c *xClipboard) serve(at, requestor, selection, target, property uint32) {
	if property == x11.AtomNone {
		property = target // as an obsolete client asks
	}
	own := c.own
	if own == nil || selection != c.clipboard {
		c.conn.NotifySelection(requestor, selection, target, x11.AtomNone, at)
		return
	}
	switch target {
	case c.targets:
		list := []uint32{c.targets, c.timestamp}
		list = append(list, slices.Sorted(maps.Keys(own.data))...)
		c.conn.ChangeProperty(requestor, property, x11.AtomAtom, 32, x11.Body(list), false)
	case c.timestamp:
		c.conn.ChangeProperty(requestor, property, x11.AtomInteger, 32, x11.Body(own.time), false)
	default:
		data, ok := own.data[target]
		if !ok {
			c.conn.NotifySelection(requestor, selection, target, x11.AtomNone, at)
			return
		}
		if len(data) > c.chunk() {
			// The requestor deletes the property for each chunk.
			for key, t := range c.out {
				if time.Since(t.started) > incrTimeout {
					delete(c.out, key)
				}
			}
			c.out[[2]uint32{requestor, property}] = &transfer{data: data, typ: own.types[target], started: time.Now()}
			c.conn.SelectInput(requestor, x11.PropertyChangeMask)
			c.conn.ChangeProperty(requestor, property, c.incr, 32, x11.Body(uint32(len(data))), false)
		} else {
			c.conn.ChangeProperty(requestor, property, own.types[target], 8, data, false)
		}
	}
	c.conn.NotifySelection(requestor, selection, target, property, at)
}

// next writes the next chunk of the transfer into property of window, once
// the requestor deleted the last; an empty chunk ends it. c.mu is held.
func (c *xClipboard) next(window, property uint32) {
	key := [2]uint32{window, property}
	t, ok := c.out[key]
	if !ok {
		return
	}
	n := min(len(t.data), c.chunk())
	c.conn.ChangeProperty(window, property, t.typ, 8, t.data[:n], false)
	t.data = t.data[n:]
	if n == 0 {
		delete(c.out, key)
		c.conn.SelectInput(window, 0)
	}
}

func (c *xClipboard) chunk() int { return min(maxChunk, c.conn.MaxRequest()-64) }

func (c *xClipboard) ChangeCount() (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count, c.conn.Err() == nil
}

func (c *xClipboard) Read() (server.ClipboardContent, error) {
	var content server.ClipboardContent
	if c.conn.Err() != nil {
		return content, server.ErrClipboardUnavailable
	}
	c.mu.Lock()
	own := c.own
	c.mu.Unlock()
	if own != nil {
		return own.content, nil
	}
	owner, err := c.conn.SelectionOwner(c.clipboard)
	if err != nil {
		return content, server.ErrClipboardUnavailable
	}
	if owner == 0 {
		return content, nil
	}
	list, err := c.convert(c.targets)
	if err != nil {
		return content, err
	}
	atoms := map[string]uint32{}
	var types []string
	for i := 0; i+4 <= len(list) && i < 256; i += 4 {
		a := binary.LittleEndian.Uint32(list[i:])
		if name, err := c.conn.AtomName(a); err == nil {
			atoms[name] = a
			types = append(types, name)
		}
	}
	if t := firstOf(types, fileTypes); t != "" {
		data, err := c.convert(atoms[t])
		if err != nil {
			return content, err
		}
		content.Files = parseFiles(data)
	}
	if t := firstOf(types, textTypes); t != "" {
		data, err := c.convert(atoms[t])
		if err != nil {
			return content, err
		}
		content.Text = string(data)
	}
	if len(content.Files) == 0 && slices.Contains(types, pngType) {
		data, err := c.convert(atoms[pngType])
		if err != nil {
			return content, err
		}
		content.PNG = data
	}
	return content, nil
}

// wait returns the next event of win that ok takes, until readTimeout.
func (c *xClipboard) wait(ok func(x11.Event) bool) (x11.Event, error) {
	t := time.NewTimer(readTimeout)
	defer t.Stop()
	for {
		select {
		case e := <-c.events:
			if ok(e) {
				return e, nil
			}
		case <-t.C:
			return x11.Event{}, errors.New("clipboard: the selection's owner did not answer")
		case <-c.conn.Done():
			return x11.Event{}, server.ErrClipboardUnavailable
		}
	}
}

// listen starts passing win's events to c.events, which stop must end.
func (c *xClipboard) listen() (stop func()) {
	c.rmu.Lock()
	c.mu.Lock()
	c.events = make(chan x11.Event, 64)
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.events = nil
		c.mu.Unlock()
		c.rmu.Unlock()
	}
}

// convert reads the selection as target from its owner, in chunks when
// the owner sends it by INCR, or nil when the owner refuses.
func (c *xClipboard) convert(target uint32) ([]byte, error) {
	stop := c.listen()
	defer stop()
	c.conn.DeleteProperty(c.win, c.property)
	c.conn.ConvertSelection(c.win, c.clipboard, target, c.property, 0)
	e, err := c.wait(func(e x11.Event) bool { return e.Type == x11.SelectionNotify && e.Uint32(16) == target })
	if err != nil {
		return nil, err
	}
	if e.Uint32(20) == x11.AtomNone {
		return nil, nil
	}
	p, err := c.conn.GetProperty(c.win, c.property, true, maxRead+1)
	if err != nil {
		return nil, server.ErrClipboardUnavailable
	}
	if p.After > 0 {
		c.conn.DeleteProperty(c.win, c.property)
		return nil, fmt.Errorf("clipboard: the selection is over %d bytes", maxRead)
	}
	if p.Type != c.incr {
		return p.Value, nil
	}
	// The property was deleted, which asks for the first chunk; each chunk
	// read and deleted asks for the next, until an empty one.
	var data []byte
	for {
		_, err := c.wait(func(e x11.Event) bool {
			return e.Type == x11.PropertyNotify && e.Uint32(8) == c.property && e.Uint8(16) == x11.PropertyNewValue
		})
		if err != nil {
			return nil, err
		}
		p, err := c.conn.GetProperty(c.win, c.property, true, maxChunk*4)
		if err != nil {
			return nil, server.ErrClipboardUnavailable
		}
		if len(p.Value) == 0 {
			return data, nil
		}
		if data = append(data, p.Value...); len(data) > maxRead {
			return nil, fmt.Errorf("clipboard: the selection is over %d bytes", maxRead)
		}
	}
}

// serverTime returns the server's time now, which a property change on win
// reports.
func (c *xClipboard) serverTime() (uint32, error) {
	stop := c.listen()
	defer stop()
	c.conn.ChangeProperty(c.win, c.property, x11.AtomInteger, 32, nil, true)
	e, err := c.wait(func(e x11.Event) bool { return e.Type == x11.PropertyNotify && e.Uint32(8) == c.property })
	if err != nil {
		return 0, err
	}
	return e.Uint32(12), nil
}

func (c *xClipboard) Write(content server.ClipboardContent) error {
	offers := map[string][]byte{}
	switch {
	case len(content.Files) > 0:
		var list, gnome strings.Builder
		gnome.WriteString("copy")
		for _, f := range content.Files {
			u := (&url.URL{Scheme: "file", Path: f}).String()
			list.WriteString(u + "\r\n")
			gnome.WriteString("\n" + u)
		}
		offers["text/uri-list"] = []byte(list.String())
		offers["x-special/gnome-copied-files"] = []byte(gnome.String())
	default:
		if content.Text != "" {
			for _, t := range textTypes {
				offers[t] = []byte(content.Text)
			}
		}
		if len(content.PNG) > 0 {
			offers[pngType] = content.PNG
		}
	}
	own := &owned{data: map[uint32][]byte{}, types: map[uint32]uint32{}, content: content}
	for name, data := range offers {
		a, err := c.conn.Atom(name)
		if err != nil {
			return server.ErrClipboardUnavailable
		}
		own.data[a] = data
		switch name {
		case "STRING":
			own.types[a] = x11.AtomString
		case "TEXT", "text/plain", "text/plain;charset=utf-8":
			own.types[a] = c.utf8
		default:
			own.types[a] = a
		}
	}
	t, err := c.serverTime()
	if err != nil {
		return server.ErrClipboardUnavailable
	}
	own.time = t
	c.mu.Lock()
	c.own = own
	c.mu.Unlock()
	c.conn.SetSelectionOwner(c.win, c.clipboard, t)
	// The owner's change is counted by the time its reply comes.
	if owner, err := c.conn.SelectionOwner(c.clipboard); err != nil || owner != c.win {
		c.mu.Lock()
		if c.own == own {
			c.own = nil
		}
		c.mu.Unlock()
		return server.ErrClipboardUnavailable
	}
	return nil
}
