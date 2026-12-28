package client

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/core"
)

// Keyboard sends a session what a software keyboard types, and the keys such
// a keyboard lacks, which the app offers as it likes, such as in a bar over
// it. An input method's text goes once it is committed, never as it is
// composed. Use it on the UI goroutine.
type Keyboard struct {
	s *Session
	// held are the modifiers held, as bits in modifierKeys' order.
	held *core.Signal[uint8]
	// composing says an input method composes in the field, and composed is
	// the field's text since, after what of it was sent before.
	composing bool
	composed  string
	before    string
	// marked is what the input method started to compose, until the field's
	// text holding it comes.
	marked string
	// sent is what the field held as its text was last sent, at sentAt. It
	// empties only once the app's empty value has reached it, so what is typed
	// next may come with sent still in front, or with the end of lastTyped, all
	// that was sent lately.
	sent      string
	sentAt    time.Time
	lastTyped string
	// key is a character's key whose text has yet to come. The empty value may
	// take that out of the field before the field reports it, so without it the
	// key is sent by itself, as late, by the next key or stopWait's timer.
	key, late string
	// deleted says a Backspace came since the text last changed, so that what
	// is left of it is no text.
	deleted  bool
	stopWait func() bool
	after    func(d time.Duration, f func()) (stop func() bool)
}

const (
	// emptiesWithin is how long after its text was sent a field may still hold
	// it.
	emptiesWithin = time.Second
	// textWait is how long a key's text may take to come.
	textWait = 100 * time.Millisecond
	// typedKept bounds lastTyped, in bytes.
	typedKept = 64
)

// modifierKeys are the modifiers Toggle takes, in the order they go down.
var modifierKeys = [...]string{"ctrl", "alt", "meta", "shift"}

func modifierBit(name string) uint8 {
	for i, k := range modifierKeys {
		if strings.EqualFold(k, name) {
			return 1 << i
		}
	}
	return 0
}

// NewKeyboard returns a keyboard for s, scoped to cx.
func NewKeyboard(cx *core.Scope, s *Session) *Keyboard {
	return &Keyboard{s: s, held: core.NewSignal(cx, uint8(0)), after: cx.AfterFunc}
}

// Input returns in as the field that takes the software keyboard's text. It
// stays empty and sets in's Value, OnChange, OnCompositionChange, OnKeyPress,
// OnSubmit, SubmitBehavior, AutoCapitalize and NoAutoCorrect; the rest, such
// as its style and focus, is the app's.
func (k *Keyboard) Input(in core.Input) core.Input {
	in.Value = func() string { return "" }
	// Each character starts an empty field, so these would change it.
	in.AutoCapitalize = core.AutoCapitalizeNone
	in.NoAutoCorrect = true
	// Return is a key like the others and leaves the keyboard up.
	in.SubmitBehavior = core.SubmitBehaviorSubmit
	in.OnSubmit = func(string) { k.Press("enter") }
	in.OnChange = func(text string) {
		key := k.takeKey()
		if k.composing {
			if k.marked != "" {
				if text != k.marked && text == k.sent+k.marked {
					k.before = k.sent
				}
				k.marked = ""
			}
			k.composed = text
			return
		}
		fresh := k.fresh(text, key)
		k.deleted = false
		k.sent, k.sentAt = text, time.Now()
		k.send(fresh)
	}
	in.OnCompositionChange = func(c core.Composition) {
		k.takeKey()
		k.late = ""
		if c.Composing {
			if !k.composing {
				k.before, k.marked = "", c.Text
			}
			k.composing = true
			return
		}
		if text := k.composed; k.composing && text != "" {
			k.sent, k.sentAt = text, time.Now()
			k.send(strings.TrimPrefix(text, k.before))
		}
		k.composing, k.composed, k.before, k.marked = false, "", "", ""
	}
	in.OnKeyPress = func(key string) {
		// While composing, it changes what the server has not got.
		if k.composing {
			return
		}
		k.sendKey()
		k.late, k.deleted = "", key == "Backspace"
		switch key {
		case "Backspace":
			k.Press("backspace")
		case "Enter": // OnSubmit's
		default:
			k.key = key
			k.stopWait = k.after(textWait, k.sendKey)
		}
	}
	return in
}

// takeKey returns the key whose text has yet to come, and forgets it.
func (k *Keyboard) takeKey() string {
	key := k.key
	k.key = ""
	if k.stopWait != nil {
		k.stopWait()
		k.stopWait = nil
	}
	return key
}

// sendKey sends the key whose text has not come.
func (k *Keyboard) sendKey() {
	if key := k.takeKey(); key != "" {
		k.late = key
		k.send(key)
	}
}

// fresh is what of the field's text was not sent yet, as key, or an edit
// without one, left it.
func (k *Keyboard) fresh(text, key string) string {
	if key == "" && k.late != "" && k.follows(text, "") {
		return "" // its text came after all
	}
	switch {
	case k.deleted && text != k.sent && strings.HasPrefix(k.sent, text):
		return "" // it went as a key
	case key != "" && k.follows(text, key):
		return key
	case key == "" && text != k.sent && time.Since(k.sentAt) < emptiesWithin:
		return strings.TrimPrefix(text, k.sent)
	}
	return text
}

// follows reports whether text is key behind the end of what was sent.
func (k *Keyboard) follows(text, key string) bool {
	before, ok := strings.CutSuffix(text, key)
	return ok && strings.HasSuffix(k.lastTyped, before)
}

// send sends text the field held, if any.
func (k *Keyboard) send(text string) {
	if text == "" {
		return
	}
	k.lastTyped += text
	if n := len(k.lastTyped) - typedKept; n > 0 {
		k.lastTyped = k.lastTyped[n:]
	}
	k.typed(text)
}

// Toggle holds a modifier, "ctrl", "alt", "meta" or "shift", for the next key
// pressed or character typed, or lets it go. Other names do nothing.
func (k *Keyboard) Toggle(modifier string) {
	if b := modifierBit(modifier); b != 0 {
		k.held.Update(func(h uint8) uint8 { return h ^ b })
	}
}

// Held reports whether Toggle holds modifier, and is reactive.
func (k *Keyboard) Held(modifier string) bool { return k.held.Get()&modifierBit(modifier) != 0 }

// Press presses and releases a key, by the names KeyUsage takes, with the
// modifiers held, and lets them go. A name it does not know does nothing.
func (k *Keyboard) Press(key string) { k.press(KeyUsage(key), false) }

// typed sends text: as text, or with modifiers held, a character's key, so
// Ctrl and C is Ctrl+C.
func (k *Keyboard) typed(text string) {
	if k.held.GetUntracked() != 0 && utf8.RuneCountInString(text) == 1 {
		if u := KeyUsage(text); u != 0 {
			r, _ := utf8.DecodeRuneInString(text)
			k.press(u, unicode.IsUpper(r))
			return
		}
	}
	k.held.Set(0)
	_ = k.s.Text(text)
}

// press presses usage with the held modifiers, and Shift when shift, then
// lets them go.
func (k *Keyboard) press(usage uint16, shift bool) {
	if usage == 0 {
		return
	}
	held := k.held.GetUntracked()
	if shift {
		held |= modifierBit("shift")
	}
	var down []uint16
	for i, name := range modifierKeys {
		if held&(1<<i) != 0 {
			down = append(down, KeyUsage(name))
		}
	}
	for _, u := range down {
		_ = k.s.Key(u, true)
	}
	_ = k.s.Key(usage, true)
	_ = k.s.Key(usage, false)
	for i := len(down) - 1; i >= 0; i-- {
		_ = k.s.Key(down[i], false)
	}
	k.held.Set(0)
}
