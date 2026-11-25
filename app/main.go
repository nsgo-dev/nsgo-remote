// Command nsgo-remote-app is NSGo Remote, the client app: saved
// connections, and a window for each one's session.
package main

import (
	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
)

// App shows the saved connections in the main window and opens a session
// window for each connection connected to.
func App(app *core.Scope) {
	cs := newConnections(app)
	nsgo.SetMainView(app, func(cx *core.Scope) core.Node {
		return ConnectionsView(cx, cs, func(c Connection) { openSession(app, c) })
	})
}

func main() { nsgo.Run(App, nsgo.WindowSize(720, 520)) }
