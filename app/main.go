// Command nsgo-remote-app is NSGo Remote, the client app: saved
// connections, and a window for each one's session.
package main

import (
	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

// App shows the saved connections in the main window and opens a session
// window for each connection connected to; on phones and tablets the
// session takes the screen in their place.
func App(app *core.Scope) {
	cs := newConnections(app)
	nsgo.SetMainView(app, func(cx *core.Scope) core.Node {
		if desktop.IsAvailable(cx) {
			return ConnectionsView(cx, cs, true, func(c Connection) { openSession(app, c) })
		}
		return mobileMain(cx, cs)
	})
}

func main() { nsgo.Run(App, nsgo.WindowSize(720, 520)) }
