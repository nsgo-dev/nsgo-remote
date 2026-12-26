package client

import (
	"errors"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

// clipboardPoll is how often a view checks this end's clipboard for a
// change.
const clipboardPoll = 500 * time.Millisecond

// syncClipboard keeps this end's clipboard and s's server's in step while
// the view lasts: it puts what the server sends on the clipboard and, on
// desktops, sends what the clipboard takes. It runs on the UI goroutine.
func syncClipboard(cx *core.Scope, s *Session) {
	if !s.SyncsClipboard() || s.cfg.OnClipboard != nil {
		return
	}
	var (
		stopped bool
		busy    bool  // a read or write is running
		last    int64 // the change count last seen or left by a write
		known   bool
		initial = true
		stop    func() bool
	)
	apply := func() {
		if stopped || busy {
			return
		}
		c, ok := s.inbox.take()
		if !ok {
			return
		}
		busy = true
		writeClipboard(cx, c, func() {
			cx.ClipboardChangeCount(func(n int64) {
				busy = false
				if n != -1 {
					last, known = n, true
				}
				initial = false
			})
		})
	}
	s.inbox.attach(func() { cx.Post(apply) })

	read := func(count int64) {
		busy = true
		done := func(c clipboardContent) {
			busy = false
			if stopped {
				return
			}
			if count != -1 {
				last, known = count, true
			}
			s.clipboardChanged(c, initial)
			initial = false
			apply() // content that came in meanwhile
		}
		cx.ReadClipboardFiles(func(uris []string) {
			var c clipboardContent
			for _, u := range uris {
				if p, err := fileURLPath(u); err == nil {
					c.Files = append(c.Files, p)
				}
			}
			cx.ReadClipboard(func(text string) {
				c.Text = text
				// Without a change count the clipboard is read on every
				// poll, too often to encode its image each time.
				if len(c.Files) > 0 || count == -1 {
					done(c)
					return
				}
				cx.ReadClipboardImage(func(img core.ClipboardImage, ok bool, err error) {
					if ok && err == nil {
						c.PNG = img.PNG
					}
					done(c)
				})
			})
		})
	}
	var poll func()
	poll = func() {
		if stopped {
			return
		}
		stop = cx.AfterFunc(clipboardPoll, poll)
		if busy || !s.SendsClipboard() || !isDesktopOS(cx.Env().OS()) {
			return
		}
		cx.ClipboardChangeCount(func(n int64) {
			if stopped || busy || (n != -1 && known && n == last) {
				return
			}
			read(n)
		})
	}
	poll()
	cx.Cleanup(func() {
		stopped = true
		s.inbox.attach(nil)
		if stop != nil {
			stop()
		}
	})
}

// writeClipboard puts c on this end's clipboard and calls done once the
// platform finished.
func writeClipboard(cx *core.Scope, c clipboardContent, done func()) {
	finish := func(error) { done() }
	switch {
	case len(c.Files) > 0:
		cx.WriteClipboardFiles(c.Files, finish)
	case len(c.PNG) > 0 && runtime.GOOS == "darwin":
		reps := []core.ClipboardRepresentation{{Type: "public.png", Data: c.PNG}}
		if c.Text != "" {
			reps = append(reps, core.ClipboardRepresentation{Type: "text/plain", Data: []byte(c.Text)})
		}
		cx.WriteClipboardItems([]core.ClipboardItem{{Representations: reps}}, finish)
	case len(c.PNG) > 0:
		// A PNG and a bitmap, which every Windows app pastes.
		cx.SetClipboardImage(c.PNG)
		done()
	default:
		cx.WriteClipboardItems([]core.ClipboardItem{{Representations: []core.ClipboardRepresentation{
			{Type: "text/plain", Data: []byte(c.Text)},
		}}}, func(err error) {
			if err != nil {
				cx.SetClipboard(c.Text) // a platform without representations
			}
			done()
		})
	}
}

// fileURLPath returns the local path a file: URL from a drop or the
// clipboard names, folders included.
func fileURLPath(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme != "file" || !strings.HasPrefix(u.Path, "/") {
		return "", errors.New("client: not a local file URL")
	}
	local := u.Host == "" || strings.EqualFold(u.Host, "localhost")
	p := u.Path
	if runtime.GOOS != "windows" {
		if !local {
			return "", errors.New("client: a file URL on another host")
		}
		return strings.TrimSuffix(p, "/"), nil
	}
	drive := len(p) >= 3 && p[2] == ':' && 'a' <= p[1]|0x20 && p[1]|0x20 <= 'z'
	switch {
	case drive && local:
		p = p[1:]
	case !local:
		p = "//" + u.Host + p
	}
	return strings.TrimSuffix(strings.ReplaceAll(p, "/", `\`), `\`), nil
}

// fileDrop returns a view's handler of files dropped on it, which sends
// them to s's server, or nil when the server takes none.
func fileDrop(s *Session) func(uris []string) {
	if s == nil || !s.CanSendFiles() {
		return nil
	}
	return func(uris []string) { dropFiles(s, uris) }
}

// dropFiles sends the files and folders dropped on a view to s's server.
func dropFiles(s *Session, uris []string) {
	var paths []string
	for _, u := range uris {
		if p, err := fileURLPath(u); err == nil && p != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) > 0 {
		s.SendFiles(paths)
	}
}
