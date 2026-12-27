package client

import (
	"strings"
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
	// the field's text since.
	composing bool
	composed  string
}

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
	return &Keyboard{s: s, held: core.NewSignal(cx, uint8(0))}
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
		if k.composing {
			k.composed = text
		} else if text != "" {
			k.typed(text)
		}
	}
	in.OnCompositionChange = func(c core.Composition) {
		k.composing = c.Composing
		if text := k.composed; !c.Composing && text != "" {
			k.composed = ""
			k.typed(text)
		}
	}
	in.OnKeyPress = func(key string) {
		// While composing, it deletes what the server has not got.
		if key == "Backspace" && !k.composing {
			k.Press("backspace")
		}
	}
	return in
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
