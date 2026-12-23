package main

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo-remote/app/locales"
	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"
)

// keysBar is the InputAccessoryView over the software keyboard.
const keysBar = "keys"

// mobileMain shows the saved connections, or the session of the one
// connected to in their place.
func mobileMain(cx *core.Scope, cs Connections) core.Node {
	open := core.NewSignal[*Connection](cx, nil)
	return core.View{Style: core.Style{FlexGrow: 1}, Children: []core.Node{
		core.Dynamic(func(cx *core.Scope) core.Node {
			if c := open.Get(); c != nil {
				return MobileSession(cx, *c, func() { open.Set(nil) })
			}
			return ConnectionsView(cx, cs, func(c Connection) { open.Set(&c) }, nil)
		}),
	}}
}

// MobileSession shows c's session on the whole screen, without the system's
// bars, under buttons to show the keyboard and to disconnect with leave.
func MobileSession(cx *core.Scope, c Connection, leave func()) core.Node {
	mobile.Immersive(cx, true)
	cx.Cleanup(func() { mobile.Immersive(cx, false) })
	readOnly := core.NewSignal(cx, c.ReadOnly)
	v := sessionView(cx, c, leave, func(cx *core.Scope, s *client.Session) core.Node {
		return sessionControls(cx, s, readOnly, leave)
	})
	v.ReadOnly = readOnly.Get
	v.OnState = func(_ client.SessionState, s *client.Session) {
		if s == nil {
			readOnly.Set(c.ReadOnly)
		} else if !s.CanControl() {
			readOnly.Set(true)
		}
	}
	return v
}

// sessionControls are the buttons over a session, and the field that takes
// the software keyboard's text with the bar of the keys it lacks.
func sessionControls(cx *core.Scope, s *client.Session, readOnly *core.Signal[bool], leave func()) core.Node {
	var field core.Ref
	typing := core.NewSignal(cx, false)
	k := &keys{s: s, held: core.NewSignal(cx, modifiers(0))}
	// composed is the text an input method last committed while composing.
	var composing bool
	var composed string

	isReadOnly := func() bool { return !s.CanControl() || readOnly.Get() }
	toggleReadOnly := func() {
		if s.CanControl() {
			ro := !readOnly.GetUntracked()
			if ro && typing.GetUntracked() {
				field.Blur()
				cx.DismissKeyboard()
			}
			readOnly.Set(ro)
		}
	}

	input := core.Input{
		Ref:                  &field,
		TestID:               "type",
		Label:                locales.Keyboard(cx),
		Value:                func() string { return "" },
		AutoCapitalize:       core.AutoCapitalizeNone,
		NoAutoCorrect:        true,
		SubmitBehavior:       core.SubmitBehaviorSubmit,
		InputAccessoryViewID: keysBar,
		HideCaret:            true,
		Style: core.Style{Position: core.Absolute, Left: core.Pt(0), Bottom: core.Pt(0),
			Width: core.Pt(1), Height: core.Pt(1), Opacity: core.Alpha(0)},
		OnChange: func(text string) {
			if composing {
				composed = text
			} else if text != "" {
				k.typed(text)
			}
		},
		OnCompositionChange: func(c core.Composition) {
			composing = c.Composing
			if !composing && composed != "" {
				k.typed(composed)
				composed = ""
			}
		},
		OnKeyPress: func(key string) {
			if key == "Backspace" {
				k.press("backspace")
			}
		},
		OnSubmit: func(string) { k.press("enter") },
		OnFocus:  func() { typing.Set(true) },
		OnBlur:   func() { typing.Set(false) },
	}

	var barButtons []core.Node
	barButtons = append(barButtons, core.Show{
		When: func() bool { return !isReadOnly() },
		Then: func(cx *core.Scope) core.Node {
			return ui.IconButton{Icon: lucide.Keyboard, Label: locales.Keyboard(cx), Variant: ui.IconButtonFilled, TestID: "keyboard",
				Selected: typing.Get,
				OnPress: func() {
					if typing.GetUntracked() {
						field.Blur()
						cx.DismissKeyboard()
					} else {
						field.Focus()
					}
				}}
		},
	})
	if s.CanControl() {
		barButtons = append(barButtons, ui.IconButton{
			Icon: func() *core.SVG {
				if isReadOnly() {
					return lucide.Eye()
				}
				return lucide.EyeOff()
			},
			Label:    locales.ReadOnly(cx),
			Variant:  ui.IconButtonFilled,
			TestID:   "read-only",
			Selected: isReadOnly,
			OnPress:  toggleReadOnly,
		})
	}
	barButtons = append(barButtons, ui.IconButton{Icon: lucide.Unplug, Label: locales.Disconnect(cx), Variant: ui.IconButtonFilled, OnPress: leave})

	buttons := core.View{
		Style: core.Style{Position: core.Absolute, Top: core.Pt(8), Right: core.Pt(8), Direction: core.Row, Gap: 8,
			MarginEnv: core.EnvEdges{Top: core.EnvSafeArea, Right: core.EnvSafeArea}},
		Children: barButtons,
	}
	return core.Group{
		core.Show{
			When: func() bool { return !isReadOnly() },
			Then: func(cx *core.Scope) core.Node { return core.Group{input, keyBar(cx, k)} },
		},
		buttons,
	}
}

// keyBar is the row of keys the software keyboard lacks, over it: Esc,
// Tab, the modifiers, which hold until the next key, and the arrows.
func keyBar(cx *core.Scope, k *keys) core.Node {
	colors := ui.ColorsOf(cx)
	key := func(text, name string) core.Node {
		return ui.Button{Variant: ui.ButtonGhost, Size: ui.SizeSmall, Text: text, TestID: "key:" + name,
			OnPress: func() { k.press(name) }}
	}
	modifier := func(text string, m modifiers) core.Node {
		return core.Dynamic(func(cx *core.Scope) core.Node {
			variant := ui.ButtonGhost
			if k.held.Get()&m != 0 {
				variant = ui.ButtonPrimary
			}
			return ui.Button{Variant: variant, Size: ui.SizeSmall, Text: text, TestID: "key:" + text,
				OnPress: func() { k.held.Update(func(h modifiers) modifiers { return h ^ m }) }}
		})
	}
	arrow := func(icon func() *core.SVG, label, name string) core.Node {
		return ui.IconButton{Icon: icon, Label: label, Variant: ui.IconButtonGhost, TestID: "key:" + name,
			OnPress: func() { k.press(name) }}
	}
	return core.InputAccessoryView{
		ID: keysBar,
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 4, Padding: core.Symmetric(4, 8),
			MarginEnv: core.EnvEdges{Left: core.EnvSafeArea, Right: core.EnvSafeArea}},
		StyleFunc: func() core.Style {
			return core.Style{Background: colors.Surface(), Borders: core.Edges{Top: 1}, BorderColors: core.EdgeColors{Top: colors.Line()}}
		},
		Children: []core.Node{
			key("Esc", "escape"),
			key("Tab", "tab"),
			modifier("Ctrl", modCtrl),
			modifier("Alt", modAlt),
			modifier("Cmd/Win", modMeta),
			core.Spacer(),
			arrow(lucide.ArrowLeft, locales.Left(cx), "left"),
			arrow(lucide.ArrowUp, locales.Up(cx), "up"),
			arrow(lucide.ArrowDown, locales.Down(cx), "down"),
			arrow(lucide.ArrowRight, locales.Right(cx), "right"),
		},
	}
}

// modifiers are the modifier keys the bar holds for the next key.
type modifiers uint8

const (
	modCtrl modifiers = 1 << iota
	modAlt
	modMeta
)

// modifierKeys are the modifiers in the order they go down.
var modifierKeys = []struct {
	m    modifiers
	name string
}{{modCtrl, "ctrl"}, {modAlt, "alt"}, {modMeta, "meta"}}

// keySender is what keys sends to, a session.
type keySender interface {
	Key(usage uint16, down bool) error
	Text(text string) error
}

// keys sends the keyboard's text and the bar's keys to a session, with the
// modifiers the bar holds.
type keys struct {
	s    keySender
	held *core.Signal[modifiers]
}

// press presses the key NSGo names name with the held modifiers, and lets
// them go.
func (k *keys) press(name string) { k.combo(client.KeyUsage(name), false) }

// typed sends text: as text, or with modifiers held, a character's key, so
// Ctrl and C is Ctrl+C.
func (k *keys) typed(text string) {
	if k.held.GetUntracked() != 0 && utf8.RuneCountInString(text) == 1 {
		r, _ := utf8.DecodeRuneInString(text)
		if u := client.KeyUsage(strings.ToLower(text)); u != 0 {
			k.combo(u, unicode.IsUpper(r))
			return
		}
	}
	k.held.Set(0)
	_ = k.s.Text(text)
}

// combo presses usage with the held modifiers, and Shift when shift, then
// lets them go.
func (k *keys) combo(usage uint16, shift bool) {
	if usage == 0 {
		return
	}
	var down []uint16
	held := k.held.GetUntracked()
	for _, mk := range modifierKeys {
		if held&mk.m != 0 {
			down = append(down, client.KeyUsage(mk.name))
		}
	}
	if shift {
		down = append(down, client.KeyUsage("shift"))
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
