package main

import (
	"net"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestConnectionSound turns a connection's sound off, which it opens with,
// and on again.
func TestConnectionSound(t *testing.T) {
	app, opened := startConnections(t, `{"version":0,"value":[{"id":"a","name":"Mac","address":"mac:47100"}]}`)
	app.Press("connection:a >> label:Edit")
	app.Press("id:sound")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	if v, _ := app.Storage().GetItem("connections"); !strings.Contains(v, `"noSound":true`) {
		t.Fatalf("stored %s", v)
	}
	app.Press("role:button Connect")
	if len(*opened) != 1 || !(*opened)[0].NoSound {
		t.Fatalf("opened %+v", *opened)
	}
	app.Press("connection:a >> label:Edit")
	app.Press("id:sound")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	if v, _ := app.Storage().GetItem("connections"); strings.Contains(v, `noSound`) {
		t.Fatalf("stored %s with the sound on", v)
	}
}

// soundServer serves a session offering sound, telling hellos whether the
// client takes it.
func soundServer(t *testing.T, takes chan<- bool) func(net.Conn) {
	return func(s net.Conn) {
		conn, hello, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}, Capabilities: wire.CapAudio}, wire.DefaultHeartbeats)
		if err != nil {
			t.Error(err)
			return
		}
		takes <- hello.Capabilities.Has(wire.CapAudio)
		for {
			if _, err := conn.Receive(); err != nil {
				return
			}
		}
	}
}

// TestSessionSound checks a session with sound offers its toggle in the bar
// and the View menu, and a connection with its sound off asks for none.
func TestSessionSound(t *testing.T) {
	takes := make(chan bool, 2)
	app, _ := startSession(t, mac, pipe(soundServer(t, takes)), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
	app.WaitFor("id:session", wait)
	if !<-takes {
		t.Error("the client asked for no sound")
	}
	app.WaitFor("id:sound", wait)
	app.Press("id:sound")
	app.ChooseMenu("View", "Sound")
	app.Find("id:sound")

	quiet := mac
	quiet.NoSound = true
	app2, _ := startSession(t, quiet, pipe(soundServer(t, takes)))
	app2.WaitFor("id:session", wait)
	if <-takes {
		t.Error("a connection without sound asked for it")
	}
	if app2.Exists("id:sound") {
		t.Error("a session without sound offers its toggle")
	}
}
