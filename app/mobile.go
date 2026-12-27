package main

import (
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
	k := client.NewKeyboard(cx, s)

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

	input := k.Input(core.Input{
		Ref:                  &field,
		TestID:               "type",
		Label:                locales.Keyboard(cx),
		InputAccessoryViewID: keysBar,
		HideCaret:            true,
		Style: core.Style{Position: core.Absolute, Left: core.Pt(0), Bottom: core.Pt(0),
			Width: core.Pt(1), Height: core.Pt(1), Opacity: core.Alpha(0)},
		OnFocus: func() { typing.Set(true) },
		OnBlur:  func() { typing.Set(false) },
	})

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
func keyBar(cx *core.Scope, k *client.Keyboard) core.Node {
	colors := ui.ColorsOf(cx)
	key := func(text, name string) core.Node {
		return ui.Button{Variant: ui.ButtonGhost, Size: ui.SizeSmall, Text: text, TestID: "key:" + name,
			OnPress: func() { k.Press(name) }}
	}
	modifier := func(text, name string) core.Node {
		return core.Dynamic(func(cx *core.Scope) core.Node {
			variant := ui.ButtonGhost
			if k.Held(name) {
				variant = ui.ButtonPrimary
			}
			return ui.Button{Variant: variant, Size: ui.SizeSmall, Text: text, TestID: "key:" + text,
				OnPress: func() { k.Toggle(name) }}
		})
	}
	arrow := func(icon func() *core.SVG, label, name string) core.Node {
		return ui.IconButton{Icon: icon, Label: label, Variant: ui.IconButtonGhost, TestID: "key:" + name,
			OnPress: func() { k.Press(name) }}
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
			modifier("Ctrl", "ctrl"),
			modifier("Alt", "alt"),
			modifier("Cmd/Win", "meta"),
			core.Spacer(),
			arrow(lucide.ArrowLeft, locales.Left(cx), "left"),
			arrow(lucide.ArrowUp, locales.Up(cx), "up"),
			arrow(lucide.ArrowDown, locales.Down(cx), "down"),
			arrow(lucide.ArrowRight, locales.Right(cx), "right"),
		},
	}
}
