package main

import (
	"context"
	"fmt"
	"io"

	"github.com/nsgo-dev/nsgo-remote/app/locales"
	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"
)

// decoders are the sessions' decoders, NSGo Media's when nil. Tests
// replace them.
var decoders client.Decoders

// statsKey toggles the statistics overlay; its four keys rarely mean
// anything to the server, which never sees them.
const statsKey = "ctrl+alt+shift+s"

// openSession opens c's session window, or shows the one already open.
func openSession(app *core.Scope, c Connection) {
	desktop.OpenWindow(app, desktop.WindowOptions{Title: c.Name, Key: "session:" + c.ID, Width: 1280, Height: 800},
		func(cx *core.Scope) core.Node { return SessionWindow(cx, c) })
}

// SessionWindow shows c's session under a bar to choose the server's
// display when it has several, turn its sound off and on, send files,
// toggle full screen and disconnect, which closes the window, as closing it disconnects. The
// session's transfers show over its picture, and its menu and statsKey
// toggle the statistics overlay.
func SessionWindow(cx *core.Scope, c Connection) core.Node {
	colors := ui.ColorsOf(cx)
	session := core.NewSignal[*client.Session](cx, nil)
	displays := core.NewSignal[*client.DisplayList](cx, nil)
	ts := newTransfers(cx)
	stats := core.NewSignal(cx, false)
	toggleStats := func() { stats.Update(func(on bool) bool { return !on }) }
	// sound plays the server's sound, when the session has it.
	sound := core.NewSignal(cx, true)
	toggleSound := func() { sound.Update(func(on bool) bool { return !on }) }
	hasSound := func() bool { s := session.Get(); return s != nil && s.HasAudio() }
	// readOnly tracks local read-only state; non-controllable sessions stay read-only.
	readOnly := core.NewSignal(cx, c.ReadOnly)
	canControl := func() bool { s := session.Get(); return s != nil && s.CanControl() }
	isReadOnly := func() bool {
		if s := session.Get(); s != nil && !s.CanControl() {
			return true
		}
		return readOnly.Get()
	}
	toggleReadOnly := func() {
		if s := session.GetUntracked(); s != nil && s.CanControl() {
			next := !readOnly.GetUntracked()
			if !next {
				_ = s.SetReadOnly(false)
			}
			readOnly.Set(next)
		}
	}
	show := func(id string) {
		if s := session.GetUntracked(); s != nil {
			s.SelectDisplay(id)
		}
	}
	cx.Effect(func() {
		var soundItem *desktop.MenuItem
		if hasSound() {
			soundItem = &desktop.MenuItem{Label: locales.Sound(cx), Checkable: true, Checked: sound.Get(), OnSelect: toggleSound}
		}
		var roItem *desktop.MenuItem
		if session.Get() != nil {
			roItem = &desktop.MenuItem{
				Label:     locales.ReadOnly(cx),
				Checkable: true,
				Checked:   isReadOnly(),
				Disabled:  !canControl(),
				OnSelect:  toggleReadOnly,
			}
		}
		desktop.SetApplicationMenu(cx, sessionMenu(cx, stats.Get(), toggleStats, roItem, soundItem, listOf(displays.Get()), show))
	})
	bar := core.View{
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8, Padding: core.Symmetric(6, 10), FlexShrink: core.NoShrink},
		StyleFunc: func() core.Style {
			return core.Style{Background: colors.Surface(), Borders: core.Edges{Bottom: 1}, BorderColors: core.EdgeColors{Bottom: colors.Line()}}
		},
		Children: []core.Node{
			core.Text{Content: c.Name, Style: core.Style{FontSize: 13, FontWeight: ui.Semibold, Color: core.ColorText}},
			core.Spacer(),
			core.Show{
				When: func() bool { return len(listOf(displays.Get()).Displays) > 1 },
				Then: func(cx *core.Scope) core.Node { return displayMenu(cx, displays, show) },
			},
			core.Show{
				When: hasSound,
				Then: func(cx *core.Scope) core.Node {
					return ui.IconButton{
						Variant: ui.IconButtonGhost,
						TestID:  "sound",
						Label:   locales.Sound(cx),
						Icon: func() *core.SVG {
							if sound.Get() {
								return lucide.Volume2()
							}
							return lucide.VolumeX()
						},
						OnPress: toggleSound,
					}
				},
			},
			core.Show{
				When: func() bool { return session.Get() != nil },
				Then: func(cx *core.Scope) core.Node {
					return ui.IconButton{
						Variant:  ui.IconButtonGhost,
						TestID:   "read-only",
						Label:    locales.ReadOnly(cx),
						Selected: isReadOnly,
						Disabled: func() bool { return !canControl() },
						Icon: func() *core.SVG {
							if isReadOnly() {
								return lucide.Eye()
							}
							return lucide.EyeOff()
						},
						OnPress: toggleReadOnly,
					}
				},
			},
			ui.Button{
				Variant:  ui.ButtonGhost,
				Size:     ui.SizeSmall,
				TestID:   "send-files",
				Text:     locales.SendFiles(cx),
				Icon:     lucide.Upload,
				Disabled: func() bool { s := session.Get(); return s == nil || isReadOnly() || !s.CanSendFiles() },
				OnPress: func() {
					s := session.GetUntracked()
					if s == nil {
						return
					}
					sendPicked(cx, locales.SendFilesTo(cx, c.Name), func(paths []string) { s.SendFiles(paths) })
				},
			},
			ui.Button{
				Variant:  ui.ButtonGhost,
				Size:     ui.SizeSmall,
				TestID:   "fullscreen",
				TextFunc: func() string { return fullScreenText(cx) },
				Icon: func() *core.SVG {
					if desktop.FullScreen(cx) {
						return lucide.Minimize()
					}
					return lucide.Maximize()
				},
				OnPress: func() { desktop.ToggleFullScreen(cx) },
			},
			ui.Button{Variant: ui.ButtonGhost, Size: ui.SizeSmall, Text: locales.Disconnect(cx), Icon: lucide.Unplug,
				OnPress: func() { desktop.CurrentWindow(cx).Close() }},
		},
	}
	v := sessionView(cx, c, func() { desktop.CurrentWindow(cx).Close() }, func(cx *core.Scope, s *client.Session) core.Node {
		return transferList(cx, ts, s.CancelTransfer)
	})
	v.OnState = func(_ client.SessionState, s *client.Session) {
		session.Set(s)
		if s == nil {
			ts.clear()
			displays.Set(nil)
			readOnly.Set(c.ReadOnly)
		} else if !s.CanControl() {
			readOnly.Set(true)
		}
	}
	v.OnDisplays = func(l client.DisplayList) { displays.Set(&l) }
	v.OnTransfer = ts.client
	v.ShowStats = stats.Get
	v.Muted = func() bool { return !sound.Get() }
	v.ReadOnly = isReadOnly
	v.Shortcuts = []string{statsKey}
	return core.View{Style: core.Style{FlexGrow: 1}, Children: []core.Node{bar, v}}
}

func fullScreenText(cx *core.Scope) string {
	if desktop.FullScreen(cx) {
		return locales.ExitFullScreen(cx)
	}
	return locales.FullScreen(cx)
}

// displayChoice is a choice of the display menu: a display by its ID, or
// all of them.
type displayChoice struct{ id, label string }

// displayChoices are the server's displays by name, numbered where names
// repeat, then all of them together.
func displayChoices(cx *core.Scope, list client.DisplayList) []displayChoice {
	names := map[string]int{}
	for _, d := range list.Displays {
		names[d.Name]++
	}
	seen := map[string]int{}
	var choices []displayChoice
	for _, d := range list.Displays {
		label := d.Name
		if names[d.Name] > 1 {
			seen[d.Name]++
			label = fmt.Sprintf("%s %d", d.Name, seen[d.Name])
		}
		choices = append(choices, displayChoice{d.ID, label})
	}
	return append(choices, displayChoice{client.AllDisplays, locales.AllDisplays(cx)})
}

// listOf returns the displays l points at, none for nil.
func listOf(l *client.DisplayList) client.DisplayList {
	if l == nil {
		return client.DisplayList{}
	}
	return *l
}

// displayMenu is the bar's menu of the server's displays, which names the
// one shown.
func displayMenu(cx *core.Scope, displays *core.Signal[*client.DisplayList], show func(id string)) core.Node {
	shown := func() string {
		l := listOf(displays.Get())
		for _, c := range displayChoices(cx, l) {
			if c.id == l.Shown {
				return c.label
			}
		}
		return locales.Display(cx)
	}
	return core.Dynamic(func(cx *core.Scope) core.Node {
		var items []core.Node
		choices := displayChoices(cx, listOf(displays.Get()))
		for i, c := range choices {
			if i == len(choices)-1 {
				items = append(items, ui.MenuSeparator{})
			}
			items = append(items, ui.MenuItem{
				Text:     c.label,
				TestID:   "display-" + c.id,
				Checked:  func() bool { return listOf(displays.Get()).Shown == c.id },
				OnSelect: func() { show(c.id) },
			})
		}
		return ui.Menu{
			Trigger:   ui.Button{Variant: ui.ButtonGhost, Size: ui.SizeSmall, Icon: lucide.Monitor, TextFunc: shown},
			Label:     locales.Display(cx),
			TestID:    "display",
			Placement: core.PlaceBottom,
			Children:  items,
		}
	})
}

// sessionMenu is the session window's application menu: on macOS the
// standard menus, and everywhere a View menu toggling the statistics, the
// sound when sound is its item and, for a server of several displays,
// choosing the one shown.
func sessionMenu(cx *core.Scope, stats bool, toggleStats func(), readOnly, sound *desktop.MenuItem, displays client.DisplayList, show func(id string)) []desktop.MenuItem {
	view := desktop.MenuItem{Label: locales.View(cx), Items: []desktop.MenuItem{
		{Label: locales.Statistics(cx), Shortcut: statsKey, Checkable: true, Checked: stats, OnSelect: toggleStats},
	}}
	if readOnly != nil {
		view.Items = append(view.Items, *readOnly)
	}
	if sound != nil {
		view.Items = append(view.Items, *sound)
	}
	if len(displays.Displays) > 1 {
		var items []desktop.MenuItem
		choices := displayChoices(cx, displays)
		for i, c := range choices {
			if i == len(choices)-1 {
				items = append(items, desktop.MenuItem{Separator: true})
			}
			items = append(items, desktop.MenuItem{Label: c.label, Checkable: true, Checked: displays.Shown == c.id, OnSelect: func() { show(c.id) }})
		}
		view.Items = append(view.Items, desktop.MenuItem{Separator: true}, desktop.MenuItem{Label: locales.Display(cx), Items: items})
	}
	if cx.Env().OS() != core.OSMacOS {
		return []desktop.MenuItem{view}
	}
	return []desktop.MenuItem{
		{Label: locales.AppName(cx), Items: []desktop.MenuItem{
			{Role: desktop.MenuAbout}, {Separator: true},
			{Role: desktop.MenuHide}, {Role: desktop.MenuHideOthers}, {Role: desktop.MenuShowAll}, {Separator: true},
			{Role: desktop.MenuQuit},
		}},
		{Label: locales.Edit(cx), Items: []desktop.MenuItem{
			{Role: desktop.MenuUndo}, {Role: desktop.MenuRedo}, {Separator: true},
			{Role: desktop.MenuCut}, {Role: desktop.MenuCopy}, {Role: desktop.MenuPaste}, {Role: desktop.MenuSelectAll},
		}},
		view,
		{Label: locales.Window(cx), Items: []desktop.MenuItem{
			{Role: desktop.MenuMinimize}, {Role: desktop.MenuZoom}, {Separator: true}, {Role: desktop.MenuClose},
		}},
	}
}

// sessionView configures client.SessionView for c with localized messages and
// labels. Read-only connections default clipboard and incoming files off.
func sessionView(cx *core.Scope, c Connection, onClose func(), overlay func(cx *core.Scope, s *client.Session) core.Node) client.SessionView {
	v := client.SessionView{
		Dial:      func(ctx context.Context) (io.ReadWriteCloser, error) { return openStream(ctx, c) },
		Decoders:  decoders,
		Clipboard: c.Clipboard,
		Codec:     c.Codec,
		NoAudio:   c.NoSound,
		Describe:  func(err error, handshake bool) string { return describe(cx, err, handshake) },
		Labels: client.SessionLabels{
			Connecting: locales.Connecting(cx, c.Name),
			Reconnect:  locales.Reconnect(cx),
			Close:      locales.Close(cx),
			RoundTrip:  locales.RoundTrip(cx),
			Latency:    locales.Latency(cx),
			FrameRate:  locales.FrameRate(cx),
			BitRate:    locales.BitRate(cx),
			Codec:      locales.Codec(cx),
			Dropped:    locales.DroppedFrames(cx),
		},
		OnClose: onClose,
		Overlay: overlay,
	}
	if c.ReadOnly {
		v.NoClipboard = true
		v.NoReceiveFiles = true
	}
	return v
}
