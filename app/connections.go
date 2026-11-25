package main

import (
	"slices"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"
	"github.com/oneo-me/nsgo-remote/app/locales"
)

// ConnectionsView lists the saved connections, adds, edits and deletes
// them, and connects to them with open. Without commands, where the app
// cannot run them, it shows and adds only TCP addresses.
func ConnectionsView(cx *core.Scope, cs Connections, commands bool, open func(Connection)) core.Node {
	colors := ui.ColorsOf(cx)
	// editing is the connection the dialog edits, nil while it is closed.
	editing := core.NewSignal[*Connection](cx, nil)
	edit := func(c Connection) { editing.Set(&c) }
	shown := cs.All
	newKind := KindCommand
	if !commands {
		shown = func() []Connection {
			return slices.DeleteFunc(slices.Clone(cs.All()), func(c Connection) bool { return c.Kind != KindTCP })
		}
		newKind = KindTCP
	}

	header := core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Padding: core.Symmetric(12, 16), Gap: 8}, Children: []core.Node{
		ui.Text(locales.Connections(cx), 17, ui.Semibold, colors.Text),
		ui.Spacer{},
		ui.Button{Variant: ui.ButtonPrimary, Icon: lucide.Plus, Text: locales.AddConnection(cx), TestID: "add",
			OnPress: func() { edit(Connection{Kind: newKind}) }},
	}}
	list := ui.ScrollView{Style: core.Style{FlexGrow: 1, FlexShrink: 1}, ContentStyle: core.Style{Padding: core.Symmetric(0, 16), Gap: 8}, Children: []core.Node{
		core.Show{
			When: func() bool { return len(shown()) == 0 },
			Then: func(cx *core.Scope) core.Node {
				return core.View{Style: core.Style{AlignItems: core.AlignCenter, Padding: core.All(48)}, Children: []core.Node{
					ui.Text(locales.NoConnections(cx), 13, ui.Regular, colors.Muted),
				}}
			},
		},
		core.Each(shown, func(c Connection) string { return c.ID }, func(cx *core.Scope, item func() Connection, _ func() int) core.Node {
			return connectionRow(cx, item, func() { open(item()) }, func() { edit(item()) }, func() { cs.Delete(item().ID) })
		}),
	}}
	return core.View{
		Style:     core.Style{FlexGrow: 1, FlexShrink: 1, PaddingEnv: core.EnvAll(core.EnvSafeArea)},
		StyleFunc: func() core.Style { return core.Style{Background: colors.Background()} },
		Children: []core.Node{
			header,
			list,
			core.Show{
				When: func() bool { return editing.Get() != nil },
				Then: func(cx *core.Scope) core.Node {
					return editDialog(cx, *editing.GetUntracked(), commands, func(c Connection) {
						cs.Save(c)
						editing.Set(nil)
					}, func() { editing.Set(nil) })
				},
			},
		},
	}
}

// connectionRow is a saved connection, its name over its command or
// address.
func connectionRow(cx *core.Scope, item func() Connection, connect, edit, remove func()) core.Node {
	colors := ui.ColorsOf(cx)
	name := ui.Textf(func() string { return item().Name }, 14, ui.Medium, colors.Text)
	target := ui.Textf(func() string { return item().Target() }, 12, ui.Regular, colors.Muted)
	target.MaxLines, target.EllipsizeMode = 1, core.EllipsizeTail
	icon := func() *core.SVG {
		if item().Kind == KindTCP {
			return lucide.Network()
		}
		return lucide.SquareTerminal()
	}
	return core.View{
		TestID: "connection:" + item().ID,
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12, Padding: core.Symmetric(10, 12),
			CornerRadius: ui.RadiusControl, BorderWidth: 1},
		StyleFunc: func() core.Style { return core.Style{Background: colors.Surface(), BorderColor: colors.Line()} },
		Children: []core.Node{
			core.Icon{SVGFunc: icon, StyleFunc: func() core.Style {
				return core.Style{Width: core.Pt(18), Height: core.Pt(18), Color: colors.Muted()}
			}},
			core.View{Style: core.Style{FlexGrow: 1, FlexShrink: 1, Gap: 2}, Children: []core.Node{name, target}},
			ui.IconButton{Icon: lucide.Pencil, Label: locales.Edit(cx), Variant: ui.IconButtonGhost, OnPress: edit},
			ui.IconButton{Icon: lucide.Trash, Label: locales.Delete(cx), Variant: ui.IconButtonGhost, OnPress: remove},
			ui.Button{Variant: ui.ButtonPrimary, Text: locales.Connect(cx), OnPress: connect},
		},
	}
}

// editDialog edits c, a new connection when it has no ID, offering a
// command only with commands.
func editDialog(cx *core.Scope, c Connection, commands bool, save func(Connection), cancel func()) core.Node {
	draft := core.NewSignal(cx, c)
	set := func(fn func(*Connection)) {
		draft.Update(func(d Connection) Connection { fn(&d); return d })
	}
	title := locales.NewConnection(cx)
	if c.ID != "" {
		title = locales.EditConnection(cx)
	}
	kind := func(k Kind, text string) core.Node {
		return ui.Radio{Text: text, TestID: "kind:" + string(k),
			Checked: func() bool { return draft.Get().Kind == k },
			OnChange: func(on bool) {
				if on {
					set(func(d *Connection) { d.Kind = k })
				}
			}}
	}
	field := func(label string, input ui.Input) core.Node {
		colors := ui.ColorsOf(cx)
		input.Label = label
		return core.View{Style: core.Style{Gap: 6}, Children: []core.Node{ui.Text(label, 12, ui.Medium, colors.Muted), input}}
	}
	kinds := core.Node(core.Group(nil))
	if commands {
		kinds = core.View{Style: core.Style{Gap: 6}, Children: []core.Node{
			ui.Text(locales.ConnectBy(cx), 12, ui.Medium, ui.ColorsOf(cx).Muted),
			ui.RadioGroup{Horizontal: true, Label: locales.ConnectBy(cx), Children: []core.Node{
				kind(KindCommand, locales.KindCommand(cx)),
				kind(KindTCP, locales.KindTCP(cx)),
			}},
		}}
	}
	submit := func() {
		if d := draft.GetUntracked(); d.Valid() {
			save(d)
		}
	}
	return ui.Dialog{
		Open: func() bool { return true },
		OnOpenChange: func(open bool, _ base.Reason) {
			if !open {
				cancel()
			}
		},
		Title: title,
		Children: []core.Node{core.View{Style: core.Style{Gap: 14}, Children: []core.Node{
			field(locales.Name(cx), ui.Input{TestID: "name", AutoFocus: true, DefaultValue: c.Name, Placeholder: locales.NamePlaceholder(cx),
				OnChange: func(s string) { set(func(d *Connection) { d.Name = s }) }, OnSubmit: func(string) { submit() }}),
			kinds,
			core.Show{
				When: func() bool { return draft.Get().Kind != KindTCP },
				Then: func(cx *core.Scope) core.Node {
					return field(locales.Command(cx), ui.Input{TestID: "command", DefaultValue: draft.GetUntracked().Command,
						Placeholder: locales.CommandPlaceholder(cx), NoAutoCorrect: true, AutoCapitalize: core.AutoCapitalizeNone,
						Style:    ui.TypeCode,
						OnChange: func(s string) { set(func(d *Connection) { d.Command = s }) }, OnSubmit: func(string) { submit() }})
				},
				Else: func(cx *core.Scope) core.Node {
					return field(locales.Address(cx), ui.Input{TestID: "address", DefaultValue: draft.GetUntracked().Address,
						Placeholder: locales.AddressPlaceholder(cx), NoAutoCorrect: true, AutoCapitalize: core.AutoCapitalizeNone,
						KeyboardType: core.KeyboardURL,
						OnChange:     func(s string) { set(func(d *Connection) { d.Address = s }) }, OnSubmit: func(string) { submit() }})
				},
			},
		}}},
		Footer: []core.Node{
			ui.Button{Variant: ui.ButtonSecondary, Text: locales.Cancel(cx), OnPress: cancel},
			ui.Button{Variant: ui.ButtonPrimary, Text: locales.Save(cx), TestID: "save",
				Disabled: func() bool { return !draft.Get().Valid() }, OnPress: submit},
		},
	}
}
