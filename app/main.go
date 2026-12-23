// Command nsgo-remote-app is NSGo Remote: saved connections and a window
// for each one's session, and on desktops the server its settings turn on,
// which keeps running in the tray with the window closed.
package main

import (
	"net"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo-remote/app/locales"
	"github.com/nsgo-dev/nsgo-remote/host"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/icons/lucide"
)

// App shows the saved connections in the main window and opens a session
// window for each connection connected to; on phones and tablets the
// session takes the screen in their place. On desktops it runs the server
// and the tray, the window hiding as it closes, and starts hidden at
// sign-in.
func App(app *core.Scope) {
	cs := newConnections(app)
	if !desktop.IsAvailable(app) {
		nsgo.SetMainView(app, func(cx *core.Scope) core.Node { return mobileMain(cx, cs) })
		return
	}
	srv := newHostServer(app)
	settings := func() { openSettings(app, srv) }
	nsgo.SetMainView(app, func(cx *core.Scope) core.Node {
		return ConnectionsView(cx, cs, func(c Connection) { openSession(app, c) }, settings)
	})
	desktop.SetShutdownMode(app, desktop.ShutdownOnExplicit)
	main := desktop.MainWindow(app)
	main.OnClosing(app, func(c *desktop.WindowClosing) {
		c.Cancel()
		main.Hide()
	})
	show := func() {
		main.Show()
		main.Focus()
	}
	desktop.OnReopen(app, show)
	if !desktop.LaunchedAtLogin(app) {
		show()
	}
	srv.stopOnQuit(app)
	newTray(app, srv, show)
}

// newTray adds the tray icon, whose menu shows the window, turns the server
// on and off, names the session's client with ways to send it files and to
// end it, shows the session's transfers, and quits.
func newTray(app *core.Scope, srv *hostServer, show func()) {
	desktop.NewTray(app, desktop.TrayOptions{
		Tooltip: locales.AppName(app),
		View:    func(cx *core.Scope) core.Node { return trayIcon(cx, srv) },
		Menu: func() []desktop.MenuItem {
			items := []desktop.MenuItem{
				{Label: locales.OpenApp(app), OnSelect: show},
				{Separator: true},
				{Label: locales.AllowRemoteControl(app), Checkable: true, Checked: core.Untracked(app, srv.on),
					OnSelect: func() { srv.setOn(!core.Untracked(app, srv.on)) }},
			}
			sessions := srv.sessionList()
			switch len(sessions) {
			case 0:
			case 1:
				sess := sessions[0]
				addr := sessionHost(sess.Address)
				label := locales.ConnectedFrom(app, addr)
				if sess.ReadOnly {
					label = locales.ConnectedReadOnly(app, addr)
				}
				items = append(items, desktop.MenuItem{Label: label, Disabled: true})
				if srv.h.CanSendFiles() {
					items = append(items, desktop.MenuItem{Label: locales.SendFilesToClient(app), OnSelect: srv.sendFiles})
				}
				items = append(items, srv.transferItems()...)
				items = append(items, desktop.MenuItem{Label: locales.Disconnect(app), OnSelect: srv.endSession})
			default:
				items = append(items, multiSessionItems(app, srv, sessions)...)
				if srv.h.CanSendFiles() {
					items = append(items, desktop.MenuItem{Label: locales.SendFilesToClient(app), OnSelect: srv.sendFiles})
				}
				items = append(items, srv.transferItems()...)
				items = append(items, desktop.MenuItem{Label: locales.DisconnectAll(app), OnSelect: srv.endSession})
			}
			return append(items, desktop.MenuItem{Separator: true},
				desktop.MenuItem{Label: locales.Quit(app), Role: desktop.MenuQuit})
		},
	})
}

func sessionHost(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

func multiSessionItems(app *core.Scope, srv *hostServer, sessions []host.SessionInfo) []desktop.MenuItem {
	counts := map[string]int{}
	for _, s := range sessions {
		counts[sessionHost(s.Address)]++
	}
	items := make([]desktop.MenuItem, 0, len(sessions))
	for _, s := range sessions {
		id := s.ID
		addr := sessionHost(s.Address)
		if counts[addr] > 1 {
			addr = s.Address
		}
		label := addr
		if s.ReadOnly {
			label = locales.ClientReadOnly(app, addr)
		}
		items = append(items, desktop.MenuItem{
			Label: label,
			Items: []desktop.MenuItem{
				{Label: locales.Disconnect(app), OnSelect: func() { srv.endSessionByID(id) }},
			},
		})
	}
	return items
}

// trayIcon is a screen, sharing while a client is connected.
func trayIcon(cx *core.Scope, srv *hostServer) core.Node {
	return core.View{Style: core.Style{FlexGrow: 1, AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter}, Children: []core.Node{
		core.Icon{
			SVGFunc: func() *core.SVG {
				if srv.state.Get().Session != "" {
					return lucide.ScreenShare()
				}
				return lucide.Monitor()
			},
			StyleFunc: func() core.Style {
				c := core.RGB(0x000000)
				if cx.Dark() {
					c = core.RGB(0xffffff)
				}
				return core.Style{Width: core.Pt(16), Height: core.Pt(16), Color: c}
			},
		},
	}}
}

func main() { nsgo.Run(App, nsgo.WindowSize(720, 520), nsgo.StartHidden()) }
