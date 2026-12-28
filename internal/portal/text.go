//go:build unix

package portal

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo-remote/internal/ibus"
)

// keyGap is how long an app gets to take a key or a text before the next text.
var keyGap = 50 * time.Millisecond

// typist types text as an input method does; an *ibus.Typist is one.
type typist interface {
	Type(text string, mark func()) (rest string, err error)
	Prefers() bool
	Release()
}

// Text types text into the field with the focus. What the keyboard's layout
// has goes as its keys, and anything else, or all of it while the user's own
// input method would compose the keys, through IBus. A character neither can
// type is left out and counted in the error, which holds nothing of the text;
// so is any Return, Tab or BackSpace behind it, as a Return would send or run
// what is not whole.
//
// It never types a character by GTK's Ctrl+Shift+U and its code: a field
// that is not ready for the next code, or knows none, takes the digits and
// the Return that ends them for the user's.
func (d *Desktop) Text(text string) error {
	s := d.current()
	if s == nil || s.viewOnly {
		return nil
	}
	missing := 0
	var why error
	for text != "" {
		n := strings.IndexFunc(text, isControl)
		if n == 0 {
			r, size := utf8.DecodeRuneInString(text)
			if sym, ok := controlKeysym(r); ok && missing > 0 {
				missing++
			} else if ok {
				s.typeKeysym(sym)
			}
			text = text[size:]
			continue
		}
		if n < 0 {
			n = len(text)
		}
		d.typing.Lock()
		if d.current() != s {
			d.typing.Unlock()
			if s.ctx.Err() != nil {
				return nil
			}
			missing, why = missing+utf8.RuneCountInString(text), errClosed
			break
		}
		m, err := d.typeRun(s, text[:n])
		d.typing.Unlock()
		if m > 0 {
			missing, why = missing+m, err
		}
		text = text[n:]
	}
	if missing > 0 {
		return fmt.Errorf("portal: left out %d characters of a text: %w", missing, why)
	}
	return nil
}

// typeRun types a run without control characters, and returns how many it
// left out and why.
func (d *Desktop) typeRun(s *session, run string) (missing int, err error) {
	eis := s.input()
	hasKey := func(r rune) bool {
		if eis != nil {
			return eis.HasKeysym(runeKeysym(r))
		}
		return r < 0x7F // the portal does not tell the layout
	}
	if strings.ContainsFunc(run, func(r rune) bool { return !hasKey(r) }) || d.typist.Prefers() {
		s.afterKey()
		run, err = d.typist.Type(run, func() {
			s.afterKey()
			s.keycode(ibus.MarkKey, true)
			s.keycode(ibus.MarkKey, false)
		})
	}
	for _, r := range run {
		if eis != nil && !hasKey(r) {
			missing++
			continue
		}
		s.typeKeysym(runeKeysym(r))
	}
	return missing, err
}

// afterKey waits until keyGap has passed since the last key or text. An app
// may queue keys and yet take committed text at once, as GTK does, so text too
// close behind a key could come before it; and foot drops a text that crosses
// the cursor's new place on its way to the compositor. Nothing tells when an
// app is done with either.
func (s *session) afterKey() {
	if last := s.lastKey.Load(); last != 0 {
		time.Sleep(keyGap - time.Since(time.Unix(0, last)))
	}
}

func (s *session) typeKeysym(sym int32) {
	s.keysym(sym, true)
	s.keysym(sym, false)
}

func isControl(r rune) bool { return r < 0x20 || r >= 0x7F && r < 0xA0 }

// controlKeysym returns the X keysym of the key a control character names.
func controlKeysym(r rune) (int32, bool) {
	switch r {
	case '\n', '\r':
		return 0xff0d, true // Return
	case '\t':
		return 0xff09, true // Tab
	case '\b':
		return 0xff08, true // BackSpace
	}
	return 0, false
}

// runeKeysym returns the X keysym typing r: Latin-1 by its code and the rest
// as Unicode keysyms.
func runeKeysym(r rune) int32 {
	if r < 0x100 {
		return int32(r)
	}
	return 0x01000000 | int32(r)
}
