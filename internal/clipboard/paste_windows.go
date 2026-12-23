//go:build windows

package clipboard

import (
	"encoding/binary"
	"errors"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nsgo-dev/nsgo-remote/server"
)

var (
	getClipboardOwner = user32.NewProc("GetClipboardOwner")
	setLastError      = kernel32.NewProc("SetLastError")
)

const (
	wmRenderFormat     = 0x0305
	wmDestroyClipboard = 0x0307
)

var (
	// pasteWait is how long a paste waits for the app to take its text
	// before going on; restoreDelay is how long the clipboard keeps the
	// last paste's text before it gets back what it held.
	pasteWait    = 500 * time.Millisecond
	restoreDelay = 400 * time.Millisecond
	retryDelay   = time.Second
)

// pasting is set from a paste until the clipboard holds again what it held
// before; meanwhile the session sees no change and a write waits for the
// restore.
var pasting atomic.Bool

var paste struct {
	mu      sync.Mutex
	clip    *win32
	saved   server.ClipboardContent
	restore *time.Timer
}

// render is the paste's text, which the clipboard hands over only when an
// app asks for it, so the paste knows its text was taken. Its fields
// belong to the clipboard window's thread, but for keysSent.
var render struct {
	text     []byte
	pending  bool
	early    bool        // taken before the keys went, as by a clipboard monitor
	keysSent atomic.Bool // the paste's keys went
	taken    chan struct{}
}

// wndProc renders the paste's text for the app that asks.
var wndProc = syscall.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmRenderFormat:
		if wParam == cfUnicodeText && render.pending {
			render.pending = false
			set(cfUnicodeText, render.text)
			if render.keysSent.Load() {
				close(render.taken)
			} else {
				render.early = true
			}
			return 0
		}
	case wmDestroyClipboard:
		render.pending = false
	}
	r, _, _ := defWindowProc.Call(hwnd, msg, wParam, lParam)
	return r
})

// Paste puts text on the clipboard, runs keys, which must paste it, and
// waits for the app to take it. A moment after the last paste the
// clipboard gets back the text, image or files it held. Neither the
// pasted text nor the restore reaches clipboard history, and the session
// sees neither as a change. It returns server.ErrClipboardUnavailable
// away from the Default desktop, as while the screen is locked.
func Paste(text string, keys func()) error {
	if !onDefaultDesktop() {
		return server.ErrClipboardUnavailable
	}
	paste.mu.Lock()
	defer paste.mu.Unlock()
	if paste.clip == nil {
		cb, err := New()
		if err != nil {
			return err
		}
		paste.clip = cb.(*win32)
	}
	c := paste.clip
	if paste.restore != nil {
		paste.restore.Stop()
	}
	if !pasting.Load() {
		saved, err := c.Read()
		if err != nil {
			return err
		}
		paste.saved = saved
		pasting.Store(true)
	}
	taken := make(chan struct{})
	var early bool
	var err error
	c.do(func() {
		if err = c.open(); err != nil {
			return
		}
		defer closeClipboard.Call()
		if r, _, e := emptyClipboard.Call(); r == 0 {
			err = e
			return
		}
		render.text, render.pending, render.early, render.taken = utf16Bytes(text), true, false, taken
		render.keysSent.Store(false)
		// A null handle renders the text when an app asks for it, and is
		// what SetClipboardData returns, failing or not.
		setLastError.Call(0)
		if _, _, e := setClipboardData.Call(cfUnicodeText, 0); e != syscall.Errno(0) {
			render.pending = false
			err = e
			return
		}
		err = markPrivate()
	})
	if err == nil {
		render.keysSent.Store(true)
		keys()
		c.do(func() { early = render.early })
		wait := pasteWait
		if early {
			// A monitor took it first, so the app's paste goes unseen.
			wait = pasteWait / 2
		}
		select {
		case <-taken:
		case <-time.After(wait):
		}
	}
	paste.restore = time.AfterFunc(restoreDelay, restoreClipboard)
	return err
}

// restoreClipboard gives the clipboard back what it held before the
// pastes, unless an app took it over since, trying again while the
// clipboard is out of reach.
func restoreClipboard() {
	paste.mu.Lock()
	defer paste.mu.Unlock()
	if !pasting.Load() {
		return
	}
	c := paste.clip
	var owned bool
	c.do(func() {
		owner, _, _ := getClipboardOwner.Call()
		owned = owner == c.hwnd
	})
	if owned {
		if !c.avail() {
			paste.restore = time.AfterFunc(retryDelay, restoreClipboard)
			return
		}
		if err := c.write(paste.saved, true); err != nil && !errors.Is(err, server.ErrClipboardUnavailable) {
			paste.restore = time.AfterFunc(retryDelay, restoreClipboard)
			return
		}
	}
	c.do(func() { render.pending = false })
	paste.saved = server.ClipboardContent{}
	pasting.Store(false)
}

// keepForRestore takes content written while a paste holds the clipboard
// as what to restore, and reports whether it did.
func keepForRestore(content server.ClipboardContent) bool {
	if !pasting.Load() {
		return false
	}
	paste.mu.Lock()
	defer paste.mu.Unlock()
	if !pasting.Load() {
		return false
	}
	paste.saved = content
	return true
}

// markPrivate keeps what the open clipboard holds out of clipboard history,
// the cloud clipboard and apps that monitor it.
func markPrivate() error {
	zero := binary.LittleEndian.AppendUint32(nil, 0)
	return errors.Join(
		set(registerFormat("ExcludeClipboardContentFromMonitorProcessing"), zero),
		set(registerFormat("CanIncludeInClipboardHistory"), zero),
		set(registerFormat("CanUploadToCloudClipboard"), zero),
	)
}
