package main

import (
	"fmt"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/oneo-me/nsgo-remote/internal/wire"
)

var phone = nsgotest.Environment(core.Environment{OS: core.OSIOS, Idiom: core.IdiomPhone})

func TestMobileShowsAddressesOnly(t *testing.T) {
	saved := `{"version":0,"value":[{"id":"c","name":"Shell","kind":"command","command":"ssh mac nsgo-remote serve --stdio"},` +
		`{"id":"t","name":"Tunnel","kind":"tcp","address":"10.0.0.2:5900"}]}`
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		cx.SetLocale("en")
		return ConnectionsView(cx, newConnections(cx), false, func(Connection) {})
	}, nsgotest.Storage(map[string]string{"connections": saved}), nsgotest.Size(390, 844), phone)
	app.Find("text:Tunnel")
	if app.Exists("text:Shell") {
		t.Fatal("a command connection shows where commands cannot run")
	}
	app.Press("id:add")
	if app.Exists("id:kind:command") || app.Exists("id:command") {
		t.Fatal("a new connection offers a command")
	}
	app.Type("id:name", "Phone")
	app.Type("id:address", "127.0.0.1:47100")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	app.Find("text:127.0.0.1:47100")
}

// keyLog records the keys and text a server receives, as text.
type keyLog struct {
	mu  sync.Mutex
	got []string
}

func (l *keyLog) add(s string) {
	l.mu.Lock()
	l.got = append(l.got, s)
	l.mu.Unlock()
}

// take waits for want and clears it.
func (l *keyLog) take(t *testing.T, app *nsgotest.App, want ...string) {
	t.Helper()
	w := strings.Join(want, " ")
	var got string
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		app.Settle()
		l.mu.Lock()
		got = strings.Join(l.got, " ")
		if got == w {
			l.got = nil
		}
		l.mu.Unlock()
		if got == w {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the server got %q, want %q", got, w)
}

func TestMobileSessionKeys(t *testing.T) {
	var keys keyLog
	oldOpen, oldDecoders := openStream, decoders
	openStream, decoders = pipe(func(s net.Conn) {
		conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
		if err != nil {
			t.Error(err)
			return
		}
		conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
		for {
			m, err := conn.Receive()
			if err != nil {
				return
			}
			switch m := m.(type) {
			case *wire.Key:
				keys.add(fmt.Sprintf("%#x:%v", m.Usage, m.Down))
			case *wire.Pointer:
				if m.Buttons != 0 {
					keys.add(fmt.Sprintf("click:%d", m.Buttons))
				}
			case *wire.Text:
				keys.add("text:" + m.Text)
			case *wire.View:
				keys.add(fmt.Sprintf("view:%dx%d", m.Width, m.Height))
			}
		}
	}), fakeDecoders{}
	t.Cleanup(func() { openStream, decoders = oldOpen, oldDecoders })
	left := false
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		cx.SetLocale("en")
		return MobileSession(cx, Connection{ID: "t", Name: "Mac", Kind: KindTCP, Address: "mac:5900"}, func() { left = true })
	}, nsgotest.Size(390, 844), phone)
	app.WaitFor("id:session", wait)

	typing := func() bool { return app.Find("id:keyboard").Props.Selected }
	app.Press("id:keyboard")
	app.WaitUntil(wait, typing)
	app.Type("id:type", "héllo")
	keys.take(t, app, "text:h", "text:é", "text:l", "text:l", "text:o")
	if runtime.GOOS == "ios" {
		// A tap on the picture clicks, leaving the keyboard up.
		app.PressAt("id:session", core.Point{X: 100, Y: 100})
		keys.take(t, app, "click:1")
		if !typing() {
			t.Fatal("a tap on the picture put the keyboard away")
		}
		t.Log("nsgotest taps the bar over the software keyboard away from where it shows, so its keys are tested headless")
		return
	}

	// The bar shows while the field has the focus.
	press := func(key string) {
		app.Focus("id:type")
		app.Press("id:key:" + key)
	}
	press("escape")
	keys.take(t, app, "0x29:true 0x29:false")
	// Ctrl holds until the next key, typed or on the bar.
	press("Ctrl")
	app.Type("id:type", "c")
	keys.take(t, app, "0xe0:true 0x6:true 0x6:false 0xe0:false")
	press("Ctrl")
	press("Cmd/Win")
	press("left")
	keys.take(t, app, "0xe0:true 0xe3:true 0x50:true 0x50:false 0xe3:false 0xe0:false")
	press("Alt")
	app.Type("id:type", "T")
	keys.take(t, app, "0xe2:true 0xe1:true 0x17:true 0x17:false 0xe1:false 0xe2:false")

	// Turning the phone sends the server its view, landscape, once it
	// settles.
	app.Resize(844, 390)
	app.Advance(time.Second)
	keys.take(t, app, "view:844x390")

	app.Press("role:button Disconnect")
	if !left {
		t.Fatal("Disconnect stayed in the session")
	}
}
