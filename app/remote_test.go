package main

import (
	"os"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestRemote connects with the command NSGO_REMOTE_COMMAND names, such as
// ssh pc nsgo-remote serve --stdio, or to the address NSGO_REMOTE_ADDRESS
// names, and waits for the server's picture through NSGo Media's decoder.
func TestRemote(t *testing.T) {
	c := Connection{ID: "remote", Name: "Remote", Kind: KindCommand, Command: os.Getenv("NSGO_REMOTE_COMMAND")}
	if a := os.Getenv("NSGO_REMOTE_ADDRESS"); a != "" {
		c.Kind, c.Address = KindTCP, a
	}
	if c.Target() == "" {
		t.Skip("set NSGO_REMOTE_COMMAND or NSGO_REMOTE_ADDRESS to connect to a server")
	}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node { return SessionWindow(cx, c) }, nsgotest.Size(1280, 800))
	app.WaitFor("id:session", 20*time.Second)
	var picture *nsgotest.View
	app.WaitUntil(20*time.Second, func() bool {
		for _, v := range app.Query("id:session >> *") {
			if v.Kind == nsgotest.KindImage && v.Image.Source.Version > 1 && v.Image.Source.Pixels != nil {
				picture = v
				return true
			}
		}
		return app.Exists("id:why")
	})
	if picture == nil {
		t.Fatalf("the session ended: %s %s", app.Find("id:why").Text, detail(app))
	}
	b := picture.Image.Source.Pixels.Bounds()
	t.Logf("picture %dx%d, frame %d", b.Dx(), b.Dy(), picture.Image.Source.Version)
}

func detail(app *nsgotest.App) string {
	if app.Exists("id:detail") {
		return app.Find("id:detail").Text
	}
	return ""
}
