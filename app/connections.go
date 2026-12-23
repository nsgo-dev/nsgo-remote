package main

import (
	"strings"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo-remote/app/locales"
	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"
)

// ConnectionsView lists the saved connections, adds, edits and deletes
// them, and connects to them with open. With settings, a button in the
// header opens them.
func ConnectionsView(cx *core.Scope, cs Connections, open func(Connection), settings func()) core.Node {
	colors := ui.ColorsOf(cx)
	// editing is the connection the dialog edits, nil while it is closed.
	editing := core.NewSignal[*Connection](cx, nil)
	edit := func(c Connection) { editing.Set(&c) }
	shown := cs.All
	settingsButton := core.Node(core.Group(nil))
	if settings != nil {
		settingsButton = ui.IconButton{Icon: lucide.Settings, Label: locales.Settings(cx), Variant: ui.IconButtonGhost,
			TestID: "settings", OnPress: settings}
	}

	header := core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Padding: core.Symmetric(12, 16), Gap: 8}, Children: []core.Node{
		core.Text{Content: locales.Connections(cx), Style: core.Style{FontSize: 17, FontWeight: ui.Semibold, Color: core.ColorText}},
		core.Spacer(),
		settingsButton,
		ui.Button{Variant: ui.ButtonPrimary, Icon: lucide.Plus, Text: locales.AddConnection(cx), TestID: "add",
			OnPress: func() { edit(Connection{}) }},
	}}
	list := ui.ScrollView{Style: core.Style{FlexGrow: 1}, ContentStyle: core.Style{Padding: core.Symmetric(0, 16), Gap: 8}, Children: []core.Node{
		core.Show{
			When: func() bool { return len(shown()) == 0 },
			Then: func(cx *core.Scope) core.Node {
				return core.View{Style: core.Style{AlignItems: core.AlignCenter, Padding: core.All(48)}, Children: []core.Node{
					core.Text{Content: locales.NoConnections(cx), Style: core.Style{FontSize: 13, FontWeight: ui.Regular, Color: core.ColorTextMuted}},
				}}
			},
		},
		core.Each(shown, func(c Connection) string { return c.ID }, func(cx *core.Scope, item func() Connection, _ func() int) core.Node {
			return connectionRow(cx, item, func() { open(item()) }, func() { edit(item()) }, func() { cs.Delete(item().ID) })
		}),
	}}
	return core.View{
		Style:     core.Style{FlexGrow: 1, PaddingEnv: core.EnvAll(core.EnvSafeArea)},
		StyleFunc: func() core.Style { return core.Style{Background: colors.Background()} },
		Children: []core.Node{
			header,
			list,
			core.Show{
				When: func() bool { return editing.Get() != nil },
				Then: func(cx *core.Scope) core.Node {
					return editDialog(cx, *editing.GetUntracked(), func(c Connection) {
						cs.Save(c)
						editing.Set(nil)
					}, func() { editing.Set(nil) })
				},
			},
		},
	}
}

// connectionRow is a saved connection, its name over its address.
func connectionRow(cx *core.Scope, item func() Connection, connect, edit, remove func()) core.Node {
	colors := ui.ColorsOf(cx)
	name := core.Text{ContentFunc: func() string { return item().Name }, Style: core.Style{FontSize: 14, FontWeight: ui.Medium, Color: core.ColorText}}
	target := core.Text{ContentFunc: func() string { return item().Address }, Style: core.Style{FontSize: 12, FontWeight: ui.Regular, Color: core.ColorTextMuted}}
	target.MaxLines, target.EllipsizeMode = 1, core.EllipsizeTail
	return core.View{
		TestID: "connection:" + item().ID,
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12, Padding: core.Symmetric(10, 12),
			CornerRadius: ui.RadiusControl, BorderWidth: 1},
		StyleFunc: func() core.Style { return core.Style{Background: colors.Surface(), BorderColor: colors.Line()} },
		Children: []core.Node{
			core.Icon{SVG: lucide.Network(), StyleFunc: func() core.Style {
				return core.Style{Width: core.Pt(18), Height: core.Pt(18), Color: colors.Muted()}
			}},
			core.View{Style: core.Style{FlexGrow: 1, Gap: 2}, Children: []core.Node{name, target}},
			ui.IconButton{Icon: lucide.Pencil, Label: locales.Edit(cx), Variant: ui.IconButtonGhost, OnPress: edit},
			ui.IconButton{Icon: lucide.Trash, Label: locales.Delete(cx), Variant: ui.IconButtonGhost, OnPress: remove},
			ui.Button{Variant: ui.ButtonPrimary, Text: locales.Connect(cx), OnPress: connect},
		},
	}
}

// draft is a connection the dialog edits, its address in parts.
type draft struct {
	Name, Host, Port string
	Clipboard        client.ClipboardMode
	Codec            string
	NoSound          bool
	ReadOnly         bool
}

func (d draft) connection(id string) Connection {
	return Connection{
		ID:        id,
		Name:      d.Name,
		Address:   joinAddress(d.Host, d.Port),
		Clipboard: d.Clipboard,
		Codec:     d.Codec,
		NoSound:   d.NoSound,
		ReadOnly:  d.ReadOnly,
	}
}

// editDialog edits c, a new connection when it has no ID.
func editDialog(cx *core.Scope, c Connection, save func(Connection), cancel func()) core.Node {
	d := core.NewSignal(cx, draft{
		Name:      c.Name,
		Host:      c.Host(),
		Port:      c.Port(),
		Clipboard: c.Clipboard,
		Codec:     c.Codec,
		NoSound:   c.NoSound,
		ReadOnly:  c.ReadOnly,
	})
	set := func(fn func(*draft)) {
		d.Update(func(v draft) draft { fn(&v); return v })
	}
	valid := func() bool { v := d.Get(); return v.connection(c.ID).Valid() && strings.TrimSpace(v.Host) != "" }
	title := locales.NewConnection(cx)
	if c.ID != "" {
		title = locales.EditConnection(cx)
	}
	labeled := func(label string, control core.Node) core.Node {
		return core.View{Style: core.Style{Gap: 6, FlexGrow: 1}, Children: []core.Node{core.Text{Content: label, Style: core.Style{FontSize: 12, FontWeight: ui.Medium, Color: core.ColorTextMuted}}, control}}
	}
	field := func(label string, input ui.Input) core.Node {
		input.Label = label
		return labeled(label, input)
	}
	submit := func() {
		if valid() {
			save(d.GetUntracked().connection(c.ID))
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
				OnChange: func(s string) { set(func(v *draft) { v.Name = s }) }, OnSubmit: func(string) { submit() }}),
			core.View{Style: core.Style{Direction: core.Row, Gap: 10}, Children: []core.Node{
				field(locales.Address(cx), ui.Input{TestID: "address", DefaultValue: c.Host(),
					Placeholder: locales.AddressPlaceholder(cx), NoAutoCorrect: true, AutoCapitalize: core.AutoCapitalizeNone,
					KeyboardType: core.KeyboardURL,
					OnChange:     func(s string) { set(func(v *draft) { v.Host = s }) }, OnSubmit: func(string) { submit() }}),
				core.View{Style: core.Style{Width: core.Pt(96), MinWidth: core.Pt(96), FlexShrink: core.NoShrink}, Children: []core.Node{
					field(locales.Port(cx), ui.Input{TestID: "port", DefaultValue: c.Port(), Placeholder: defaultPort,
						KeyboardType: core.KeyboardNumber,
						OnChange:     func(s string) { set(func(v *draft) { v.Port = s }) }, OnSubmit: func(string) { submit() }}),
				}},
			}},
			labeled(locales.Clipboard(cx), ui.Select[client.ClipboardMode]{TestID: "clipboard", Label: locales.Clipboard(cx),
				Style:    core.Style{Width: core.Pct(100)},
				Value:    func() client.ClipboardMode { return d.Get().Clipboard },
				OnChange: func(m client.ClipboardMode) { set(func(v *draft) { v.Clipboard = m }) },
				Options: []ui.Option[client.ClipboardMode]{
					{Value: client.ClipboardBoth, Label: locales.ClipboardBoth(cx)},
					{Value: client.ClipboardClientToServer, Label: locales.ClipboardToServer(cx)},
					{Value: client.ClipboardServerToClient, Label: locales.ClipboardFromServer(cx)},
					{Value: client.ClipboardOff, Label: locales.ClipboardOff(cx)},
				}}),
			labeled(locales.Codec(cx), ui.Select[string]{TestID: "codec", Label: locales.Codec(cx),
				Style:    core.Style{Width: core.Pct(100)},
				Value:    func() string { return d.Get().Codec },
				OnChange: func(name string) { set(func(v *draft) { v.Codec = name }) },
				Options: []ui.Option[string]{
					{Value: "", Label: locales.CodecAuto(cx)},
					{Value: codec.H264, Label: "H.264"},
					{Value: codec.HEVC, Label: "HEVC"},
					{Value: codec.AV1, Label: "AV1"},
				}}),
			core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, JustifyContent: core.JustifySpaceBetween}, Children: []core.Node{
				core.Text{Content: locales.Sound(cx), Style: core.Style{FontSize: 12, FontWeight: ui.Medium, Color: core.ColorTextMuted}},
				ui.Switch{TestID: "sound", Label: locales.Sound(cx),
					Checked:  func() bool { return !d.Get().NoSound },
					OnChange: func(on bool) { set(func(v *draft) { v.NoSound = !on }) }},
			}},
			core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, JustifyContent: core.JustifySpaceBetween}, Children: []core.Node{
				core.Text{Content: locales.ReadOnly(cx), Style: core.Style{FontSize: 12, FontWeight: ui.Medium, Color: core.ColorTextMuted}},
				ui.Switch{TestID: "readOnly", Label: locales.ReadOnly(cx),
					Checked:  func() bool { return d.Get().ReadOnly },
					OnChange: func(ro bool) { set(func(v *draft) { v.ReadOnly = ro }) }},
			}},
		}}},
		Footer: []core.Node{
			ui.Button{Variant: ui.ButtonSecondary, Text: locales.Cancel(cx), OnPress: cancel},
			ui.Button{Variant: ui.ButtonPrimary, Text: locales.Save(cx), TestID: "save",
				Disabled: func() bool { return !valid() }, OnPress: submit},
		},
	}
}
