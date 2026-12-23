package main

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func TestServerReadOnlyAndAllowMultipleSettings(t *testing.T) {
	address := freeAddress(t)
	app, d := serverApp(t, serverOn(address))
	app.Press("id:settings")
	app.Settle()
	settings := app.Surface("title:Settings")

	settings.Press("id:readOnly")
	settings.Press("id:allowMultiple")
	until(t, app, "readOnly and allowMultiple stored", func() bool {
		v, _ := app.Storage().GetItem("server")
		return strings.Contains(v, `"readOnly":true`) && strings.Contains(v, `"allowMultiple":true`)
	})

	// Wait for the restarted server to accept two concurrent clients, both
	// server-enforced read-only without changing the display mode.
	var c1, c2 *client.Session
	until(t, app, "server serving read-only", func() bool {
		conn, err := net.Dial("tcp", address)
		if err != nil {
			return false
		}
		s, err := client.Connect(conn, client.Config{
			Decoders: fakeDecoders{}, Presenter: noPresenter{},
			Width: view.Width, Height: view.Height, Scale: view.Scale,
		})
		if err != nil {
			return false
		}
		if !s.ServerReadOnly() {
			s.Close()
			return false
		}
		c1 = s
		return true
	})
	t.Cleanup(func() { c1.Close() })
	if c1.CanControl() || !c1.ReadOnly() {
		t.Fatalf("c1: CanControl=%v ReadOnly=%v, want false, true", c1.CanControl(), c1.ReadOnly())
	}

	conn2, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial second viewer: %v", err)
	}
	c2, err = client.Connect(conn2, client.Config{
		Decoders: fakeDecoders{}, Presenter: noPresenter{},
		Width: view.Width, Height: view.Height, Scale: view.Scale,
	})
	if err != nil {
		t.Fatalf("connect second viewer: %v", err)
	}
	t.Cleanup(func() { c2.Close() })
	if !c2.ServerReadOnly() || c2.CanControl() {
		t.Fatalf("c2: ServerReadOnly=%v CanControl=%v, want true, false", c2.ServerReadOnly(), c2.CanControl())
	}
	if m := d.mode(); m != original {
		t.Errorf("display changed to %+v during read-only sessions, want %+v", m, original)
	}

	// Toggle read-only back off and verify a new client regains control.
	c1.Close()
	c2.Close()
	settings.Press("id:readOnly")
	until(t, app, "readOnly cleared in storage", func() bool {
		v, _ := app.Storage().GetItem("server")
		return !strings.Contains(v, "readOnly")
	})
	var c3 *client.Session
	until(t, app, "server serving interactive again", func() bool {
		conn, err := net.Dial("tcp", address)
		if err != nil {
			return false
		}
		s, err := client.Connect(conn, client.Config{
			Decoders: fakeDecoders{}, Presenter: noPresenter{},
			Width: view.Width, Height: view.Height, Scale: view.Scale,
		})
		if err != nil {
			return false
		}
		if s.ServerReadOnly() {
			s.Close()
			return false
		}
		c3 = s
		return true
	})
	t.Cleanup(func() { c3.Close() })
	if !c3.CanControl() {
		t.Fatal("c3.CanControl() = false after disabling readOnly")
	}
	until(t, app, "display follows controller again", func() bool { return d.mode() == view })
	c3.Close()
	until(t, app, "display restored after c3", func() bool { return d.mode() == original })
}

func TestTrayMultiSessionDisconnect(t *testing.T) {
	address := freeAddress(t)
	storage := map[string]string{
		"server": `{"version":0,"value":{"on":true,"address":"` + address + `","allowMultiple":true}}`,
	}
	app, d := serverApp(t, storage)

	// Connect interactive controller + read-only viewer.
	c1 := connectClient(t, app, address)
	until(t, app, "display follows controller", func() bool { return d.mode() == view })

	conn2, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := client.Connect(conn2, client.Config{
		Decoders: fakeDecoders{}, Presenter: noPresenter{}, ReadOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c2.Close() })

	// Tray menu lists both sessions as submenus and offers "Disconnect all".
	var roLabel string
	until(t, app, "both sessions in tray menu", func() bool {
		labels := trayMenu(app)
		hasAll := false
		roLabel = ""
		for _, l := range labels {
			if l == "Disconnect all" {
				hasAll = true
			}
			if strings.HasSuffix(l, " (read-only)") {
				roLabel = l
			}
		}
		if !hasAll || roLabel == "" {
			app.ClosePopup()
			return false
		}
		return true
	})

	// Disconnect ONLY the read-only viewer via its submenu.
	app.ChoosePopup(roLabel, "Disconnect")
	app.Settle()
	select {
	case <-c2.Done():
	case <-time.After(wait):
		t.Fatal("read-only viewer did not disconnect via tray submenu")
	}
	select {
	case <-c1.Done():
		t.Fatal("controller disconnected when only read-only viewer was targeted")
	default:
	}

	// Tray now collapses back to single-session menu.
	until(t, app, "single-session tray menu", func() bool {
		labels := strings.Join(trayMenu(app), "|")
		app.ClosePopup()
		return strings.Contains(labels, "Connected: 127.0.0.1") && !strings.Contains(labels, "Disconnect all")
	})

	// Connect a third read-only viewer and test "Disconnect all".
	conn3, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	c3, err := client.Connect(conn3, client.Config{
		Decoders: fakeDecoders{}, Presenter: noPresenter{}, ReadOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c3.Close() })

	until(t, app, "Disconnect all back in tray", func() bool {
		labels := strings.Join(trayMenu(app), "|")
		if !strings.Contains(labels, "Disconnect all") {
			app.ClosePopup()
			return false
		}
		return true
	})
	app.ChoosePopup("Disconnect all")
	app.Settle()

	for name, s := range map[string]*client.Session{"c1": c1, "c3": c3} {
		select {
		case <-s.Done():
		case <-time.After(wait):
			t.Fatalf("%s did not disconnect after Disconnect all", name)
		}
	}
	until(t, app, "display restored after Disconnect all", func() bool { return d.mode() == original })
}

func TestConnectionReadOnlySetting(t *testing.T) {
	app, opened := startConnections(t, `{"version":0,"value":[{"id":"a","name":"Mac","address":"mac:47100"}]}`)
	app.Press("connection:a >> label:Edit")
	if app.Find("id:readOnly").Props.Checked {
		t.Fatal("readOnly switch checked by default, want false")
	}
	app.Press("id:readOnly")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	if v, _ := app.Storage().GetItem("connections"); !strings.Contains(v, `"readOnly":true`) {
		t.Fatalf("stored %s, want readOnly:true", v)
	}
	app.Press("role:button Connect")
	if len(*opened) != 1 || !(*opened)[0].ReadOnly {
		t.Fatalf("opened %+v, want ReadOnly=true", *opened)
	}
	app.Press("connection:a >> label:Edit")
	if !app.Find("id:readOnly").Props.Checked {
		t.Fatal("readOnly switch not checked when reopening saved read-only connection")
	}
	app.Press("id:readOnly")
	app.Press("id:save")
	app.WaitForGone("id:save", wait)
	if v, _ := app.Storage().GetItem("connections"); strings.Contains(v, "readOnly") {
		t.Fatalf("stored %s after clearing readOnly", v)
	}
}

func TestDesktopSessionReadOnlyToggleAndLock(t *testing.T) {
	t.Run("controllable_toggle", func(t *testing.T) {
		var keys keyLog
		oldOpen, oldDecoders := openStream, decoders
		openStream, decoders = pipe(func(s net.Conn) {
			conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}, Capabilities: wire.CapFiles}, wire.DefaultHeartbeats)
			if err != nil {
				return
			}
			conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
			for {
				m, err := conn.Receive()
				if err != nil {
					return
				}
				if k, ok := m.(*wire.Key); ok {
					keys.add(fmt.Sprintf("%#x:%v", k.Usage, k.Down))
				}
			}
		}), fakeDecoders{}
		t.Cleanup(func() { openStream, decoders = oldOpen, oldDecoders })
		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			cx.SetLocale("en")
			return SessionWindow(cx, Connection{ID: "c", Name: "Mac", Address: "mac:47100"})
		}, nsgotest.Size(800, 600), desktopMac)
		app.WaitFor("id:read-only", wait)

		if !app.Enabled("id:read-only") || app.Find("id:read-only").Props.Selected {
			t.Fatalf("initial read-only button: enabled=%v selected=%v, want true, false",
				app.Enabled("id:read-only"), app.Find("id:read-only").Props.Selected)
		}
		if !app.Enabled("id:send-files") {
			t.Fatal("send-files disabled on interactive CapFiles session")
		}

		// Toggle read-only ON: send-files becomes disabled and keys are suppressed.
		app.Press("id:read-only")
		app.Settle()
		if !app.Find("id:read-only").Props.Selected {
			t.Fatal("read-only button not selected after toggle")
		}
		if app.Enabled("id:send-files") {
			t.Fatal("send-files still enabled while read-only")
		}
		app.Focus("id:session")
		app.KeyCodeDown("KeyA")
		app.KeyCodeUp("KeyA")
		time.Sleep(40 * time.Millisecond)
		keys.mu.Lock()
		got := len(keys.got)
		keys.mu.Unlock()
		if got != 0 {
			t.Fatalf("server received %d keys while read-only, want 0", got)
		}

		// Toggle read-only OFF: input and send-files resume.
		app.Press("id:read-only")
		app.Settle()
		if app.Find("id:read-only").Props.Selected {
			t.Fatal("read-only button still selected after toggling off")
		}
		if !app.Enabled("id:send-files") {
			t.Fatal("send-files still disabled after leaving read-only")
		}
		app.Focus("id:session")
		app.KeyCodeDown("KeyA")
		app.KeyCodeUp("KeyA")
		keys.take(t, app, "0x4:true 0x4:false")
	})

	t.Run("server_enforced_locked", func(t *testing.T) {
		app, _ := startSession(t, Connection{ID: "s", Name: "Mac", Address: "mac:47100"}, pipe(func(s net.Conn) {
			conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}, Capabilities: wire.CapReadOnly}, wire.DefaultHeartbeats)
			if err != nil {
				return
			}
			<-conn.Done()
		}))
		app.WaitFor("id:read-only", wait)
		if !app.Find("id:read-only").Props.Selected {
			t.Fatal("read-only button not selected on server-enforced read-only session")
		}
		if app.Enabled("id:read-only") {
			t.Fatal("read-only button enabled on server-enforced read-only session, want disabled")
		}
	})

	t.Run("connection_readonly_defaults", func(t *testing.T) {
		gotHello := make(chan *wire.Hello, 1)
		app, _ := startSession(t, Connection{ID: "r", Name: "Mac", Address: "mac:47100", ReadOnly: true}, pipe(func(s net.Conn) {
			conn, h, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}, Capabilities: wire.CapClipboard | wire.CapFiles}, wire.DefaultHeartbeats)
			if err != nil {
				return
			}
			gotHello <- h
			<-conn.Done()
		}))
		app.WaitFor("id:read-only", wait)
		var h *wire.Hello
		select {
		case h = <-gotHello:
		case <-time.After(wait):
			t.Fatal("timed out waiting for client Hello")
		}
		if !h.Capabilities.Has(wire.CapReadOnly) {
			t.Errorf("read-only connection missing CapReadOnly: %#x", h.Capabilities)
		}
		if h.Capabilities.Has(wire.CapClipboard) || h.Capabilities.Has(wire.CapServerFiles) || h.Capabilities.Has(wire.CapFiles) {
			t.Errorf("read-only app connection should default clipboard/files off: %#x", h.Capabilities)
		}
		if !app.Find("id:read-only").Props.Selected || app.Enabled("id:read-only") {
			t.Errorf("read-only button on ReadOnly connection: selected=%v enabled=%v, want true, false",
				app.Find("id:read-only").Props.Selected, app.Enabled("id:read-only"))
		}
	})
}

func TestMobileSessionReadOnlyHidesKeyboard(t *testing.T) {
	t.Run("server_readonly", func(t *testing.T) {
		oldOpen, oldDecoders := openStream, decoders
		openStream, decoders = pipe(func(s net.Conn) {
			conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}, Capabilities: wire.CapReadOnly}, wire.DefaultHeartbeats)
			if err != nil {
				return
			}
			conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
			<-conn.Done()
		}), fakeDecoders{}
		t.Cleanup(func() { openStream, decoders = oldOpen, oldDecoders })

		left := false
		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			cx.SetLocale("en")
			return MobileSession(cx, Connection{ID: "m", Name: "Mac", Address: "mac:47100"}, func() { left = true })
		}, nsgotest.Size(390, 844), phone)
		app.WaitFor("id:session", wait)

		if app.Exists("id:keyboard") || app.Exists("id:type") || app.Exists("id:key:escape") {
			t.Fatal("mobile read-only session should hide keyboard button, hidden input, and keyBar")
		}
		if app.Exists("id:read-only") {
			t.Fatal("mobile non-controllable session should not show read-only toggle button")
		}
		app.Press("role:button Disconnect")
		if !left {
			t.Fatal("Disconnect failed on mobile read-only session")
		}
	})

	t.Run("controllable_toggle", func(t *testing.T) {
		oldOpen, oldDecoders := openStream, decoders
		openStream, decoders = pipe(func(s net.Conn) {
			conn, _, err := wire.Open(s, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
			if err != nil {
				return
			}
			conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
			<-conn.Done()
		}), fakeDecoders{}
		t.Cleanup(func() { openStream, decoders = oldOpen, oldDecoders })

		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			cx.SetLocale("en")
			return MobileSession(cx, Connection{ID: "m2", Name: "Mac", Address: "mac:47100"}, func() {})
		}, nsgotest.Size(390, 844), phone)
		app.WaitFor("id:keyboard", wait)
		app.Find("id:read-only")

		app.Press("id:read-only")
		app.WaitForGone("id:keyboard", wait)
		if app.Exists("id:type") {
			t.Fatal("hidden input still present while mobile read-only is active")
		}

		app.Press("id:read-only")
		app.WaitFor("id:keyboard", wait)
	})
}
