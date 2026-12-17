package main

import (
	"context"
	"net"
	"runtime"
	"strconv"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/oneo-me/nsgo-remote/app/locales"
	"github.com/oneo-me/nsgo-remote/host"
	"github.com/oneo-me/nsgo-remote/server"
)

// serverSettings are the settings of the server built into desktop builds.
type serverSettings struct {
	On      bool   `json:"on"`
	Address string `json:"address"`
	// NoVirtualDisplay keeps the display on its own modes.
	NoVirtualDisplay bool `json:"noVirtualDisplay,omitempty"`
}

// platform replaces the system's backends for the server when set. Tests
// set it.
var platform func() (server.Config, host.DisplayBackend, error)

// hostServer is the server the app's settings turn on, listening where
// they say. Its host starts and stops on a goroutine of its own, as
// restoring a journal and ending a session wait on the system.
type hostServer struct {
	app      *core.Scope
	settings *core.Persisted[serverSettings]
	state    *core.Signal[host.State]
	// failed is why the server could not start, empty once it did.
	failed *core.Signal[string]
	// transfers are the session's files sent either way.
	transfers *transfers
	h         *host.Host
	jobs      chan func()
}

// newHostServer makes the app's server, starting it if its settings are on.
func newHostServer(app *core.Scope) *hostServer {
	s := &hostServer{
		app:       app,
		settings:  core.NewPersisted(app, "server", serverSettings{Address: host.DefaultAddress}, core.PersistOptions{}),
		state:     core.NewSignal(app, host.State{}),
		failed:    core.NewSignal(app, ""),
		transfers: newTransfers(app),
		h:         &host.Host{Platform: platform},
		jobs:      make(chan func(), 8),
	}
	s.h.OnChange = func() {
		st := s.h.State()
		app.Post(func() {
			if st.Session != s.state.GetUntracked().Session {
				s.transfers.clear()
			}
			s.state.Set(st)
		})
	}
	s.h.OnTransfer = func(t server.Transfer) { app.Post(func() { s.transfers.server(t) }) }
	go func() {
		for job := range s.jobs {
			job()
		}
	}()
	if s.settings.Get().On {
		s.apply()
	}
	return s
}

// on reports whether the settings turn the server on, tracked.
func (s *hostServer) on() bool { return s.settings.Get().On }

// address is where the server listens, tracked.
func (s *hostServer) address() string {
	if a := s.settings.Get().Address; a != "" {
		return a
	}
	return host.DefaultAddress
}

// setOn turns the server on or off, asking on macOS for what it needs to
// capture the screen and inject input as it turns on.
func (s *hostServer) setOn(on bool) {
	s.settings.Update(func(v serverSettings) serverSettings { v.On = on; return v })
	if on {
		askPermissions(s.app)
	}
	s.apply()
}

// setAddress moves the server to address, restarting it if it is on.
func (s *hostServer) setAddress(address string) {
	if address == core.Untracked(s.app, s.address) {
		return
	}
	s.settings.Update(func(v serverSettings) serverSettings { v.Address = address; return v })
	s.apply()
}

// virtualDisplay reports whether the settings let the server add a
// virtual display of the client's size, tracked.
func (s *hostServer) virtualDisplay() bool { return !s.settings.Get().NoVirtualDisplay }

// setVirtualDisplay lets the server add virtual displays or not, restarting
// it if it is on, as a session reads the setting as it starts.
func (s *hostServer) setVirtualDisplay(on bool) {
	if on == core.Untracked(s.app, s.virtualDisplay) {
		return
	}
	s.settings.Update(func(v serverSettings) serverSettings { v.NoVirtualDisplay = !on; return v })
	s.apply()
}

// apply stops the server, and starts it again where the settings say when
// they turn it on.
func (s *hostServer) apply() {
	on := core.Untracked(s.app, s.on)
	address := core.Untracked(s.app, s.address)
	noVirtual := !core.Untracked(s.app, s.virtualDisplay)
	s.jobs <- func() {
		s.h.Stop()
		s.h.NoVirtualDisplay = noVirtual
		why := ""
		if on {
			if err := s.h.Start(address); err != nil {
				why = err.Error()
			}
		}
		s.app.Post(func() { s.failed.Set(why) })
	}
}

// endSession ends the running session, which restores the display.
func (s *hostServer) endSession() { s.h.EndSession() }

// sendFiles asks the user for files and sends them to the session's
// client, into its downloads.
func (s *hostServer) sendFiles() {
	sendPicked(s.app, locales.SendFilesToClient(s.app), func(paths []string) { s.h.SendFiles(paths) })
}

// transferItems are the tray's items of the session's transfers: each
// running one cancels it, and each failed one says why and goes.
func (s *hostServer) transferItems() []desktop.MenuItem {
	var items []desktop.MenuItem
	for _, r := range s.transfers.rows.GetUntracked() {
		id := r.ID
		if r.Failed != "" {
			items = append(items, desktop.MenuItem{Label: r.name() + ": " + locales.TransferFailed(s.app, r.Failed),
				OnSelect: func() { s.transfers.dismiss(id) }})
			continue
		}
		items = append(items, desktop.MenuItem{Label: locales.CancelTransfer(s.app, r.name(), strconv.Itoa(r.percent())),
			OnSelect: func() { s.h.CancelTransfer(id) }})
	}
	return items
}

// stop stops the server, then runs done on the graph's goroutine.
func (s *hostServer) stop(done func()) {
	s.jobs <- func() {
		s.h.Stop()
		s.app.Post(done)
	}
}

// stopOnQuit stops the server before the app quits, so its session ends
// and the display is restored; a journal the quit cuts short is restored as
// the server next starts.
func (s *hostServer) stopOnQuit(app *core.Scope) {
	desktop.OnQuitRequest(app, func(q *desktop.QuitRequest) {
		if q.Forced() || !s.state.GetUntracked().Listening {
			return
		}
		done := q.Defer()
		s.stop(func() { done(true) })
	})
	app.OnQuit(func(ctx context.Context) {
		stopped := make(chan struct{})
		go func() { s.h.Stop(); close(stopped) }()
		select {
		case <-stopped:
		case <-ctx.Done():
		}
	})
}

// sessionText names the client of the running session, empty without one.
func (s *hostServer) sessionText(cx *core.Scope) string {
	from := s.state.Get().Session
	if from == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(from); err == nil {
		from = h
	}
	return locales.ConnectedFrom(cx, from)
}

// askPermissions asks on macOS for Screen Recording, then Accessibility,
// guiding the user to each the app lacks in System Settings.
func askPermissions(cx *core.Scope) {
	if runtime.GOOS != "darwin" {
		return
	}
	var ask func(ps []core.Permission)
	ask = func(ps []core.Permission) {
		if len(ps) == 0 {
			return
		}
		p, rest := ps[0], ps[1:]
		cx.RequestPermission(p, func(st core.PermissionStatus) {
			if st.Allowed() {
				ask(rest)
				return
			}
			desktop.GuidePermission(cx, p, desktop.GuideOptions{}, func(core.PermissionStatus) { ask(rest) })
		})
	}
	ask([]core.Permission{core.PermissionScreenRecording, core.PermissionAccessibility})
}
