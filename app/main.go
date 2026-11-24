// Command nsgo-remote-app is NSGo Remote, the client app.
package main

import (
	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
)

// Root is the app's window.
func Root(cx *core.Scope) core.Node {
	return core.View{Style: core.Style{FlexGrow: 1}}
}

func main() { nsgo.Run(Root, nsgo.WindowSize(1100, 700)) }
