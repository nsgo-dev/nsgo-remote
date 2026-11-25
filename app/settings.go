package main

import (
	"net"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/ui"
	"github.com/oneo-me/nsgo-remote/app/locales"
)

// openSettings opens the settings window, or shows the one already open.
func openSettings(app *core.Scope, s *hostServer) {
	desktop.OpenWindow(app, desktop.WindowOptions{Title: locales.Settings(app), Key: "settings", Width: 460, Height: 210,
		Constraints: desktop.WindowConstraints{NoMinimize: true}},
		func(cx *core.Scope) core.Node { return SettingsView(cx, s) })
}

// SettingsView turns the server on and off, sets where it listens and
// whether the app starts at sign-in.
func SettingsView(cx *core.Scope, s *hostServer) core.Node {
	colors := ui.ColorsOf(cx)
	host, port, _ := net.SplitHostPort(core.Untracked(cx, s.address))
	draft := core.NewSignal(cx, [2]string{host, port})
	commit := func() {
		d := draft.GetUntracked()
		if a := joinAddress(d[0], d[1]); validAddress(a) {
			s.setAddress(a)
		}
	}
	addressField := func(title, id string, i int, keyboard core.KeyboardType, value, placeholder string) core.Node {
		return ui.FormField{Title: title, TestID: id, Input: core.Input{TestID: id + ":input", DefaultValue: value,
			Placeholder: placeholder, NoAutoCorrect: true, AutoCapitalize: core.AutoCapitalizeNone, KeyboardType: keyboard,
			Invalid: func() bool { d := draft.Get(); return !validAddress(joinAddress(d[0], d[1])) },
			OnChange: func(v string) {
				draft.Update(func(d [2]string) [2]string { d[i] = v; return d })
			},
			OnSubmit: func(string) { commit() }, OnBlur: commit}}
	}
	login := core.NewSignal(cx, false)
	desktop.LaunchAtLogin(cx, login.Set)

	return core.View{
		Style:     core.Style{FlexGrow: 1, FlexShrink: 1, Padding: core.All(16), Gap: 16},
		StyleFunc: func() core.Style { return core.Style{Background: colors.Background()} },
		Children: []core.Node{
			ui.FormSection{
				FooterFunc: func() string { return s.failed.Get() },
				Children: []core.Node{
					ui.FormRow{Title: locales.AllowRemoteControl(cx), Control: ui.Switch{
						TestID: "server", Label: locales.AllowRemoteControl(cx),
						Checked: s.on, OnChange: func(on bool) { s.setOn(on) }}},
					addressField(locales.Address(cx), "listen", 0, core.KeyboardURL, host, "127.0.0.1"),
					addressField(locales.Port(cx), "port", 1, core.KeyboardNumber, port, defaultPort),
				},
			},
			ui.FormSection{Children: []core.Node{
				ui.FormRow{Title: locales.StartAtSignIn(cx), Control: ui.Switch{
					TestID: "login", Label: locales.StartAtSignIn(cx), Checked: login.Get,
					OnChange: func(on bool) { login.Set(on); desktop.SetLaunchAtLogin(cx, on) }}},
			}},
		},
	}
}
