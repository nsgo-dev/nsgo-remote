package client

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

const sessionWait = 5 * time.Second

func TestSessionViewLayoutConnectRenderOverlayAndRetry(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	allowDial := make(chan struct{})
	endFirst := make(chan struct{})
	var attempts atomic.Int32
	var gotViewMu sync.Mutex
	var gotView wire.View

	var statesMu sync.Mutex
	var states []SessionState
	var connectedSession *Session
	var closedCalled atomic.Bool

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return SessionView{
			TestID:   "remote",
			Decoders: dec,
			Labels:   SessionLabels{Connecting: "Linking…"},
			Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
				n := attempts.Add(1)
				if n == 1 {
					select {
					case <-allowDial:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				cli, srv := net.Pipe()
				go func() {
					conn, hello, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
					if err != nil {
						return
					}
					if n == 1 {
						gotViewMu.Lock()
						gotView = hello.View
						gotViewMu.Unlock()
					}
					conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
					if n == 1 {
						<-endFirst
						conn.Close("maintenance")
						return
					}
					<-conn.Done()
				}()
				return cli, nil
			},
			OnState: func(st SessionState, s *Session) {
				statesMu.Lock()
				states = append(states, st)
				if st == SessionConnected {
					connectedSession = s
				}
				statesMu.Unlock()
			},
			OnClose: func() { closedCalled.Store(true) },
			Overlay: func(cx *core.Scope, s *Session) core.Node {
				return core.Text{Content: "overlay:" + s.Codec(), TestID: "overlay"}
			},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop, PixelRatio: 2}))

	// Connecting indicator shows while Dial blocks.
	app.WaitFor("id:remote", sessionWait)
	app.WaitFor("text:Linking…", sessionWait)

	close(allowDial)
	app.WaitFor("id:session", sessionWait)
	app.WaitFor("id:overlay", sessionWait)
	if got := app.Find("id:overlay").Text; got != "overlay:h264" {
		t.Errorf("overlay text = %q, want %q", got, "overlay:h264")
	}

	// Verify physical size and pixel ratio were measured before Dial.
	gotViewMu.Lock()
	v := gotView
	gotViewMu.Unlock()
	if v.Width != 800 || v.Height != 400 || math.Abs(float64(v.Scale)-2) > 1e-6 {
		t.Errorf("initial Hello.View = %+v, want 800x400@2", v)
	}

	// Verify picture frame renders through SessionView -> client.View.
	statesMu.Lock()
	s1 := connectedSession
	statesMu.Unlock()
	if s1 == nil {
		t.Fatal("OnState(SessionConnected) did not receive a session")
	}
	app.WaitUntil(sessionWait, func() bool {
		app.Advance(16 * time.Millisecond)
		s1.frames.mu.Lock()
		shown := s1.frames.shown != nil
		s1.frames.mu.Unlock()
		return shown
	})

	// Server ends the session -> error view with Close and Reconnect appears.
	close(endFirst)
	app.WaitFor("text:The server ended the session: maintenance", sessionWait)
	app.Find("role:button Close")
	app.Find("role:button Reconnect")

	// Close button calls OnClose.
	app.Press("role:button Close")
	if !closedCalled.Load() {
		t.Error("pressing Close did not invoke OnClose")
	}

	// Reconnect starts a new attempt and connects again.
	app.Press("role:button Reconnect")
	app.WaitFor("id:session", sessionWait)

	statesMu.Lock()
	gotStates := append([]SessionState(nil), states...)
	statesMu.Unlock()
	wantStates := []SessionState{
		SessionConnecting,
		SessionConnected,
		SessionEnded,
		SessionWaiting,
		SessionConnecting,
		SessionConnected,
	}
	if len(gotStates) != len(wantStates) {
		t.Fatalf("states = %v, want %v", gotStates, wantStates)
	}
	for i := range wantStates {
		if gotStates[i] != wantStates[i] {
			t.Fatalf("states = %v, want %v", gotStates, wantStates)
		}
	}
}

func TestSessionViewRefusedNoCloseButtonAndCustomDescribe(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	var attempts atomic.Int32
	var sawHandshake atomic.Bool

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return SessionView{
			Decoders: dec,
			Labels:   SessionLabels{Reconnect: "Try again"},
			Describe: func(err error, handshake bool) string {
				sawHandshake.Store(handshake)
				var closed *ClosedError
				if errors.As(err, &closed) {
					return "custom:" + closed.Reason
				}
				return err.Error()
			},
			Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
				n := attempts.Add(1)
				cli, srv := net.Pipe()
				go func() {
					if n == 1 {
						wire.Refuse(srv, "busy right now")
						return
					}
					conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
					if err != nil {
						return
					}
					<-conn.Done()
				}()
				return cli, nil
			},
		}
	}, nsgotest.Size(400, 200))

	app.WaitFor("text:custom:busy right now", sessionWait)
	if !sawHandshake.Load() {
		t.Error("Describe did not receive handshake=true for refusal")
	}
	if app.Exists("role:button Close") {
		t.Error("Close button rendered when OnClose is nil")
	}
	app.Press("role:button Try again")
	app.WaitFor("id:session", sessionWait)
}

func TestSessionViewCleanupCancelsDialAndClosesSession(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}

	t.Run("cancels_dial", func(t *testing.T) {
		dialStarted := make(chan struct{})
		dialCanceled := make(chan struct{})
		var shown *core.Signal[bool]

		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			shown = core.NewSignal(cx, true)
			return core.Show{
				When: shown.Get,
				Then: func(cx *core.Scope) core.Node {
					return SessionView{
						Decoders: dec,
						Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
							close(dialStarted)
							<-ctx.Done()
							close(dialCanceled)
							return nil, ctx.Err()
						},
					}
				},
			}
		}, nsgotest.Size(400, 200))

		select {
		case <-dialStarted:
		case <-time.After(sessionWait):
			t.Fatal("Dial was not called")
		}
		app.Post(func() { shown.Set(false) })
		app.Settle()
		select {
		case <-dialCanceled:
		case <-time.After(sessionWait):
			t.Fatal("unmounting SessionView did not cancel Dial context")
		}
	})

	t.Run("closes_stream_during_handshake", func(t *testing.T) {
		handshakeStarted := make(chan struct{})
		streamClosed := make(chan struct{})
		var shown *core.Signal[bool]

		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			shown = core.NewSignal(cx, true)
			return core.Show{
				When: shown.Get,
				Then: func(cx *core.Scope) core.Node {
					return SessionView{
						Decoders: dec,
						Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
							cli, srv := net.Pipe()
							go func() {
								// Hold the server side open without replying so Connect blocks.
								buf := make([]byte, 256)
								close(handshakeStarted)
								for {
									if _, err := srv.Read(buf); err != nil {
										close(streamClosed)
										srv.Close()
										return
									}
								}
							}()
							return cli, nil
						},
					}
				},
			}
		}, nsgotest.Size(400, 200))

		select {
		case <-handshakeStarted:
		case <-time.After(sessionWait):
			t.Fatal("handshake did not start")
		}
		app.Post(func() { shown.Set(false) })
		app.Settle()
		select {
		case <-streamClosed:
		case <-time.After(sessionWait):
			t.Fatal("unmounting SessionView did not close stream during handshake")
		}
	})

	t.Run("closes_connected_session", func(t *testing.T) {
		serverDone := make(chan struct{})
		var shown *core.Signal[bool]

		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			shown = core.NewSignal(cx, true)
			return core.Show{
				When: shown.Get,
				Then: func(cx *core.Scope) core.Node {
					return SessionView{
						Decoders: dec,
						Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
							cli, srv := net.Pipe()
							go func() {
								conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
								if err != nil {
									return
								}
								for {
									if _, err := conn.Receive(); err != nil {
										close(serverDone)
										return
									}
								}
							}()
							return cli, nil
						},
					}
				},
			}
		}, nsgotest.Size(400, 200))

		app.WaitFor("id:session", sessionWait)
		app.Post(func() { shown.Set(false) })
		app.Settle()
		select {
		case <-serverDone:
		case <-time.After(sessionWait):
			t.Fatal("unmounting SessionView did not close the active session")
		}
	})
}

func TestSessionViewPictureScale(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	var gotHelloMu sync.Mutex
	var gotHello wire.View
	received := make(chan wire.Message, 16)

	var picScale *core.Signal[float64]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		picScale = core.NewSignal(cx, 2.0)
		return SessionView{
			TestID:       "remote",
			Decoders:     dec,
			PictureScale: picScale.Get,
			Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
				cli, srv := net.Pipe()
				go func() {
					conn, hello, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
					if err != nil {
						return
					}
					gotHelloMu.Lock()
					gotHello = hello.View
					gotHelloMu.Unlock()
					for {
						m, err := conn.Receive()
						if err != nil {
							return
						}
						received <- m
					}
				}()
				return cli, nil
			},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop, PixelRatio: 2}))

	app.WaitFor("id:session", sessionWait)

	// Initial Hello.View: 400x200pt @ PixelRatio 2 / PictureScale 2 -> 400x200@2.
	gotHelloMu.Lock()
	hv := gotHello
	gotHelloMu.Unlock()
	if hv.Width != 400 || hv.Height != 200 || math.Abs(float64(hv.Scale)-2) > 1e-6 {
		t.Errorf("initial Hello.View = %+v, want 400x200@2", hv)
	}

	// Updating PictureScale reactively sends Resize immediately without waiting 250ms.
	app.Post(func() { picScale.Set(1.25) })
	app.Settle()
	v := nextMsg[*wire.View](t, received)
	// 400*2/1.25 = 640, 200*2/1.25 = 320.
	if v.Width != 640 || v.Height != 320 || math.Abs(float64(v.Scale)-2) > 1e-6 {
		t.Errorf("reactive PictureScale=1.25 resize = %+v, want 640x320@2", v)
	}
}

func TestSessionViewInvertScroll(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}
	received := make(chan wire.Message, 16)

	var invert *core.Signal[bool]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		invert = core.NewSignal(cx, true)
		return SessionView{
			TestID:       "remote",
			Decoders:     dec,
			InvertScroll: invert.Get,
			Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
				cli, srv := net.Pipe()
				go func() {
					conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
					if err != nil {
						return
					}
					for {
						m, err := conn.Receive()
						if err != nil {
							return
						}
						received <- m
					}
				}()
				return cli, nil
			},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))

	app.WaitFor("id:session", sessionWait)

	// InvertScroll=true negates both dx and dy on the inner View.
	app.Wheel("id:session", core.Point{X: 50, Y: 100}, core.Modifiers{})
	expectWheel(t, received, -60, 120)

	// Toggling InvertScroll to false restores default wheel direction.
	app.Post(func() { invert.Set(false) })
	app.Settle()
	app.Wheel("id:session", core.Point{X: 50, Y: 100}, core.Modifiers{})
	expectWheel(t, received, 60, -120)
}

func TestSessionViewOneFingerScrolls(t *testing.T) {
	received := make(chan wire.Message, 16)
	var session *Session
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return SessionView{
			Decoders:         &fakeDecoders{codecs: []string{"h264"}},
			OneFingerScrolls: func() bool { return true },
			OnState:          func(_ SessionState, s *Session) { session = s },
			Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
				cli, srv := net.Pipe()
				go func() {
					conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
					if err != nil {
						return
					}
					conn.SendPicture(&wire.AccessUnit{Width: 160, Height: 100, Key: true, Data: []byte{1}})
					for {
						m, err := conn.Receive()
						if err != nil {
							return
						}
						received <- m
					}
				}()
				return cli, nil
			},
		}
	}, nsgotest.Size(400, 200), nsgotest.Environment(core.Environment{OS: core.OSIOS, Idiom: core.IdiomPhone}))
	app.WaitFor("id:session", sessionWait)
	app.WaitUntil(sessionWait, func() bool {
		app.Advance(16 * time.Millisecond)
		session.frames.mu.Lock()
		defer session.frames.mu.Unlock()
		return session.frames.shown != nil
	})

	f := app.Touch("id:session", core.Point{X: 200, Y: 100})
	f.Move(core.Point{X: 200, Y: 50})
	f.Lift()
	expectPointer(t, received, 80, 50, 0)
	expectWheel(t, received, 0, -120)

	// Held still, a finger right-clicks as it lifts, or drags as it moves.
	f = app.Touch("id:session", core.Point{X: 200, Y: 100})
	app.Advance(holdTime)
	expectNoInput(t, received, 50*time.Millisecond)
	f.Lift()
	expectPointer(t, received, 80, 50, 0)
	expectPointer(t, received, 80, 50, wire.ButtonRight)
	expectPointer(t, received, 80, 50, 0)
	f = app.Touch("id:session", core.Point{X: 200, Y: 100})
	app.Advance(holdTime)
	f.Move(core.Point{X: 240, Y: 100})
	f.Lift()
	expectPointer(t, received, 80, 50, 0)
	expectPointer(t, received, 80, 50, wire.ButtonLeft)
	expectPointer(t, received, 100, 50, wire.ButtonLeft)
	expectPointer(t, received, 100, 50, 0)
	expectNoInput(t, received, 50*time.Millisecond)
}

// TestSessionViewBackground checks that the background shows around the picture too, following the theme where it names one of its colors.
func TestSessionViewBackground(t *testing.T) {
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		th := cx.Theme().Clone()
		th.Light.Colors["around"], th.Dark.Colors["around"] = core.RGB(0xffffff), core.RGB(0x102030)
		cx.SetTheme(th)
		return SessionView{
			Decoders: &fakeDecoders{codecs: []string{"h264"}},
			Style:    core.Style{Background: core.ThemeColor("around")},
			Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
				cli, srv := net.Pipe()
				go func() {
					conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
					if err != nil {
						return
					}
					for {
						if _, err := conn.Receive(); err != nil {
							return
						}
					}
				}()
				return cli, nil
			},
		}
	}, nsgotest.Size(400, 200))
	app.WaitFor("id:session", sessionWait)
	for _, c := range []struct {
		dark bool
		want core.Color
	}{{false, core.RGB(0xffffff)}, {true, core.RGB(0x102030)}} {
		app.SetEnvironment(core.Environment{Dark: c.dark})
		app.Settle()
		if got := app.Find("id:session").Style.Background; got != c.want {
			t.Errorf("dark %v: the background is %#x, want %#x", c.dark, got, c.want)
		}
	}
}

func TestSessionViewAuth(t *testing.T) {
	dec := &fakeDecoders{codecs: []string{"h264"}}

	t.Run("custom_OnAuth_handles_immediate_request", func(t *testing.T) {
		gotResp := make(chan *wire.AuthResponse, 1)
		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			return SessionView{
				TestID:   "remote",
				Decoders: dec,
				OnAuth: func(s *Session, req AuthRequest) {
					if req.NeedUsername {
						_ = s.Authenticate("bob", "hunter2")
					}
				},
				Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
					cli, srv := net.Pipe()
					go func() {
						conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
						if err != nil {
							return
						}
						// Send AuthRequest immediately after handshake.
						_ = conn.Send(&wire.AuthRequest{NeedUsername: true, Message: "Locked"})
						for {
							m, err := conn.Receive()
							if err != nil {
								return
							}
							if resp, ok := m.(*wire.AuthResponse); ok {
								gotResp <- resp
							}
						}
					}()
					return cli, nil
				},
			}
		}, nsgotest.Size(400, 200))

		app.WaitFor("id:session", sessionWait)
		select {
		case resp := <-gotResp:
			if resp.Username != "bob" || resp.Password != "hunter2" {
				t.Fatalf("AuthResponse = %+v, want bob/hunter2", resp)
			}
		case <-time.After(sessionWait):
			t.Fatal("timed out waiting for AuthResponse")
		}
	})

	t.Run("default_inline_prompt_submits_credentials", func(t *testing.T) {
		gotResp := make(chan *wire.AuthResponse, 1)
		app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
			return SessionView{
				TestID:   "remote",
				Decoders: dec,
				Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
					cli, srv := net.Pipe()
					go func() {
						conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}}, wire.DefaultHeartbeats)
						if err != nil {
							return
						}
						_ = conn.Send(&wire.AuthRequest{NeedUsername: true, Message: "Enter macOS login"})
						for {
							m, err := conn.Receive()
							if err != nil {
								return
							}
							if resp, ok := m.(*wire.AuthResponse); ok {
								gotResp <- resp
							}
						}
					}()
					return cli, nil
				},
			}
		}, nsgotest.Size(500, 400))

		app.WaitFor("id:auth-overlay", sessionWait)
		if got := app.Find("id:auth-message").Text; got != "Enter macOS login" {
			t.Errorf("auth-message = %q, want %q", got, "Enter macOS login")
		}
		app.Type("id:auth-username", "alice")
		app.Type("id:auth-password", "s3cr3t")
		app.Press("id:auth-submit")

		select {
		case resp := <-gotResp:
			if resp.Username != "alice" || resp.Password != "s3cr3t" {
				t.Fatalf("AuthResponse = %+v, want alice/s3cr3t", resp)
			}
		case <-time.After(sessionWait):
			t.Fatal("timed out waiting for inline prompt AuthResponse")
		}
	})
}

// SessionView hands the server's displays to the app on its goroutine, and
// the session switches them.
func TestSessionViewDisplays(t *testing.T) {
	lists := make(chan DisplayList, 4)
	selected := make(chan string, 4)
	var session atomic.Pointer[Session]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return SessionView{
			Decoders: &fakeDecoders{codecs: []string{"h264"}},
			Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
				cli, srv := net.Pipe()
				go func() {
					conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}, Capabilities: wire.CapDisplays}, wire.DefaultHeartbeats)
					if err != nil {
						return
					}
					conn.Send(&wire.DisplayList{Displays: []wire.DisplayInfo{{ID: "a", Primary: true}, {ID: "b"}}, Shown: "a"})
					for {
						m, err := conn.Receive()
						if err != nil {
							return
						}
						if m, ok := m.(*wire.SelectDisplay); ok {
							selected <- m.ID
							conn.Send(&wire.DisplayList{Displays: []wire.DisplayInfo{{ID: "a", Primary: true}, {ID: "b"}}, Shown: m.ID})
						}
					}
				}()
				return cli, nil
			},
			OnState: func(st SessionState, s *Session) {
				if s != nil {
					session.Store(s)
				}
			},
			OnDisplays: func(l DisplayList) {
				lists <- l
			},
		}
	}, nsgotest.Size(400, 200))
	app.WaitFor("id:session", sessionWait)
	app.WaitUntil(sessionWait, func() bool { app.Advance(time.Millisecond); return len(lists) > 0 })
	if l := <-lists; len(l.Displays) != 2 || l.Shown != "a" {
		t.Fatalf("listed %+v", l)
	}
	s := session.Load()
	if !s.CanSelectDisplay() {
		t.Fatal("a server with displays does not switch them")
	}
	s.SelectDisplay(AllDisplays)
	select {
	case id := <-selected:
		if id != AllDisplays {
			t.Errorf("selected %q", id)
		}
	case <-time.After(sessionWait):
		t.Fatal("the server heard no choice")
	}
	app.WaitUntil(sessionWait, func() bool { app.Advance(time.Millisecond); return len(lists) > 0 })
	if l := <-lists; l.Shown != AllDisplays || s.Displays().Shown != AllDisplays {
		t.Errorf("after showing all: %+v", l)
	}
}

// TestSessionViewPrivacyScreen asks for the server's cover as PrivacyScreen
// says, not before it does, and again in the session after a lost one.
func TestSessionViewPrivacyScreen(t *testing.T) {
	asked := make(chan bool, 8)
	heard := make(chan Privacy, 8)
	var server atomic.Pointer[wire.Conn]
	var private *core.Signal[bool]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		private = core.NewSignal(cx, false)
		return SessionView{
			Decoders: &fakeDecoders{codecs: []string{"h264"}},
			Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
				cli, srv := net.Pipe()
				go func() {
					conn, _, err := wire.Open(srv, wire.Hello{Codecs: []string{"h264"}, Capabilities: wire.CapPrivacyScreen}, wire.DefaultHeartbeats)
					if err != nil {
						return
					}
					server.Store(conn)
					for {
						m, err := conn.Receive()
						if err != nil {
							return
						}
						if m, ok := m.(*wire.PrivacyScreen); ok {
							asked <- m.On
							state := wire.PrivacyOff
							if m.On {
								state = wire.PrivacyOn
							}
							conn.Send(&wire.PrivacyScreenState{State: state})
						}
					}
				}()
				return cli, nil
			},
			PrivacyScreen: private.Get,
			OnPrivacy: func(p Privacy) {
				heard <- p
				if p.State == PrivacyLifted {
					private.Set(false)
				}
			},
		}
	}, nsgotest.Size(400, 200))
	want := func(on bool, state PrivacyState) {
		t.Helper()
		app.WaitUntil(sessionWait, func() bool { app.Advance(time.Millisecond); return len(asked) > 0 && len(heard) > 0 })
		if got := <-asked; got != on {
			t.Errorf("the view asked for %v, want %v", got, on)
		}
		if got := <-heard; got.State != state {
			t.Errorf("the view heard %v, want %v", got.State, state)
		}
	}
	app.WaitFor("id:session", sessionWait)
	app.Post(func() { private.Set(true) })
	app.Advance(time.Millisecond)
	want(true, PrivacyOn) // the first word: nothing was asked before

	server.Load().Close("bye")
	app.WaitFor("Reconnect", sessionWait)
	app.Press("role:button Reconnect")
	app.WaitFor("id:session", sessionWait)
	want(true, PrivacyOn)

	server.Load().Send(&wire.PrivacyScreenState{State: wire.PrivacyLifted})
	app.WaitUntil(sessionWait, func() bool { app.Advance(time.Millisecond); return len(heard) > 0 })
	if got := <-heard; got.State != PrivacyLifted {
		t.Errorf("the view heard %v, want that it was lifted", got.State)
	}
	want(false, PrivacyOff)
}
