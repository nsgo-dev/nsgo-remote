package main

import (
	"context"
	"io"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"
	"github.com/oneo-me/nsgo-remote/app/locales"
	"github.com/oneo-me/nsgo-remote/client"
)

// decoders are the sessions' decoders, NSGo Media's when nil. Tests
// replace them.
var decoders client.Decoders

// openSession opens c's session window, or shows the one already open.
func openSession(app *core.Scope, c Connection) {
	desktop.OpenWindow(app, desktop.WindowOptions{Title: c.Name, Key: "session:" + c.ID, Width: 1280, Height: 800},
		func(cx *core.Scope) core.Node { return SessionWindow(cx, c) })
}

// SessionWindow shows c's session under a bar to send files, toggle full
// screen and disconnect, which closes the window, as closing it
// disconnects. The session's transfers show over its picture.
func SessionWindow(cx *core.Scope, c Connection) core.Node {
	colors := ui.ColorsOf(cx)
	session := core.NewSignal[*client.Session](cx, nil)
	ts := newTransfers(cx)
	bar := core.View{
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8, Padding: core.Symmetric(6, 10), FlexShrink: core.NoShrink},
		StyleFunc: func() core.Style {
			return core.Style{Background: colors.Surface(), Borders: core.Edges{Bottom: 1}, BorderColors: core.EdgeColors{Bottom: colors.Line()}}
		},
		Children: []core.Node{
			ui.Text(c.Name, 13, ui.Semibold, colors.Text),
			ui.Spacer{},
			ui.Button{
				Variant:  ui.ButtonGhost,
				Size:     ui.SizeSmall,
				TestID:   "send-files",
				Text:     locales.SendFiles(cx),
				Icon:     lucide.Upload,
				Disabled: func() bool { s := session.Get(); return s == nil || !s.CanSendFiles() },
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
		}
	}
	v.OnTransfer = ts.client
	return core.View{Style: core.Style{FlexGrow: 1}, Children: []core.Node{bar, v}}
}

func fullScreenText(cx *core.Scope) string {
	if desktop.FullScreen(cx) {
		return locales.ExitFullScreen(cx)
	}
	return locales.FullScreen(cx)
}

// sessionView configures client.SessionView for c with localized messages and
// labels.
func sessionView(cx *core.Scope, c Connection, onClose func(), overlay func(cx *core.Scope, s *client.Session) core.Node) client.SessionView {
	return client.SessionView{
		Dial:      func(ctx context.Context) (io.ReadWriteCloser, error) { return openStream(ctx, c) },
		Decoders:  decoders,
		Clipboard: c.Clipboard,
		Describe:  func(err error, handshake bool) string { return describe(cx, err, handshake) },
		Labels: client.SessionLabels{
			Connecting: locales.Connecting(cx, c.Name),
			Reconnect:  locales.Reconnect(cx),
			Close:      locales.Close(cx),
		},
		OnClose: onClose,
		Overlay: overlay,
	}
}
