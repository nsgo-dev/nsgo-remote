package client

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// startKeyboard shows a field with the test ID type for a session's Keyboard,
// and returns the field, post, which runs its events, and expect, which waits for the keys and text the
// server gets, a key pressed as +4 and released as -4.
func startKeyboard(t *testing.T) (app *nsgotest.App, k *Keyboard, in core.Input, post func(func()), expect func(want ...string)) {
	t.Helper()
	s, peer := connectPipe(t, &fakeDecoders{codecs: []string{"h264"}}, Config{Width: 400, Height: 200, Scale: 1})
	app = nsgotest.Start(t, func(cx *core.Scope) core.Node {
		k = NewKeyboard(cx, s)
		in = k.Input(core.Input{TestID: "type", Label: "Keyboard"})
		return in
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSIOS, Idiom: core.IdiomPhone}))
	post = func(f func()) {
		t.Helper()
		app.Post(f)
		app.Settle()
	}
	return app, k, in, post, func(want ...string) {
		t.Helper()
		var got []string
		// A character of its own marks the end of what was sent so far.
		if err := s.Text("\x00"); err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case m := <-peer.received:
				switch m := m.(type) {
				case *wire.Key:
					sign := "-"
					if m.Down {
						sign = "+"
					}
					got = append(got, fmt.Sprintf("%s%x", sign, m.Usage))
					continue
				case *wire.Text:
					if m.Text != "\x00" {
						got = append(got, m.Text)
						continue
					}
				default:
					continue
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the server heard nothing")
			}
			break
		}
		if g, w := strings.Join(got, " "), strings.Join(want, " "); g != w {
			t.Errorf("the server got %q, want %q", g, w)
		}
	}
}

func TestKeyboardKeys(t *testing.T) {
	app, k, _, post, expect := startKeyboard(t)
	app.Type("id:type", "hé!")
	expect("h", "é", "!")
	app.Submit("id:type")
	app.KeyPress("id:type", "Backspace")
	expect("+28", "-28", "+2a", "-2a")

	// Modifiers hold until the next key, typed or pressed.
	post(func() { k.Toggle("ctrl"); k.Toggle("Meta"); k.Toggle("alt"); k.Toggle("alt"); k.Toggle("tab") })
	for name, want := range map[string]bool{"ctrl": true, "meta": true, "alt": false, "shift": false, "tab": false} {
		if k.Held(name) != want {
			t.Errorf("%s held: %v, want %v", name, !want, want)
		}
	}
	post(func() { k.Press("left") })
	expect("+e0", "+e3", "+50", "-50", "-e3", "-e0")
	post(func() { k.Press("left") })
	expect("+50", "-50")
	post(func() { k.Toggle("ctrl") })
	app.Type("id:type", "cc")
	expect("+e0", "+6", "-6", "-e0", "c")
	post(func() { k.Toggle("ctrl") })
	app.Type("id:type", "C")
	expect("+e0", "+e1", "+6", "-6", "-e1", "-e0")
	post(func() { k.Toggle("shift"); k.Press("tab") })
	expect("+e1", "+2b", "-2b", "-e1")

	// A character without a key goes as text, and lets the modifiers go; a
	// key without a name does nothing.
	post(func() { k.Toggle("ctrl") })
	app.Type("id:type", "é")
	post(func() { k.Press("no such key") })
	expect("é")
	if k.Held("ctrl") {
		t.Error("é left Ctrl held")
	}
}

// The field reports a composition as iOS's Pinyin keyboard makes it: the text
// changes with every letter, spaced by syllable, before it is committed.
func TestKeyboardComposition(t *testing.T) {
	_, k, in, post, expect := startKeyboard(t)
	compose := func(marked ...string) {
		for _, m := range marked {
			post(func() {
				in.OnKeyPress(m[len(m)-1:])
				in.OnCompositionChange(core.Composition{Composing: true, Text: m})
				in.OnChange(m)
			})
		}
	}
	end := func(text string) {
		post(func() {
			in.OnChange(text)
			in.OnCompositionChange(core.Composition{})
		})
	}
	// Return commits the letters, a candidate its characters.
	compose("h", "he", "he\u2006l", "he\u2006l\u2006l", "he\u2006l\u2006lo")
	expect()
	end("hello")
	expect("hello")
	compose("n", "ni", "ni\u2006h")
	end("你好")
	expect("你好")

	// The input method may end one without another change to the text.
	compose("n", "你")
	post(func() { in.OnCompositionChange(core.Composition{}) })
	expect("你")

	// Backspace deletes letters nobody sent, down to none.
	compose("n", "ni")
	post(func() { in.OnKeyPress("Backspace") })
	compose("n")
	post(func() { in.OnKeyPress("Backspace") })
	end("")
	expect()
	// After it, Backspace is the server's again, and nothing is left over.
	post(func() { in.OnKeyPress("Backspace"); in.OnChange("a") })
	expect("+2a", "-2a", "a")

	// A modifier waits for the character committed.
	post(func() { k.Toggle("ctrl") })
	compose("c")
	expect()
	end("c")
	expect("+e0", "+6", "-6", "-e0")
}
