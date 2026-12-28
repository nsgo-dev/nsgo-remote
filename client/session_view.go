package client

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/ui"
)

// SessionState is where a SessionView's connection attempt is.
type SessionState int

const (
	// SessionWaiting waits for the view's first non-zero layout size.
	SessionWaiting SessionState = iota
	// SessionConnecting is dialing the stream and running the handshake.
	SessionConnecting
	// SessionConnected is showing the live session.
	SessionConnected
	// SessionEnded is showing why the session could not start or ended.
	SessionEnded
)

// SessionLabels are the strings SessionView displays while connecting, in
// the statistics overlay and when a session ends. Empty fields fall back to
// English defaults.
type SessionLabels struct {
	Connecting string
	Reconnect  string
	Close      string

	RoundTrip string
	Latency   string
	FrameRate string
	BitRate   string
	Codec     string
	Dropped   string
}

func (l SessionLabels) withDefaults() SessionLabels {
	if l.Connecting == "" {
		l.Connecting = "Connecting…"
	}
	if l.Reconnect == "" {
		l.Reconnect = "Reconnect"
	}
	if l.Close == "" {
		l.Close = "Close"
	}
	for _, d := range []struct {
		label *string
		def   string
	}{
		{&l.RoundTrip, "Round trip"}, {&l.Latency, "Latency"}, {&l.FrameRate, "Frame rate"},
		{&l.BitRate, "Bit rate"}, {&l.Codec, "Codec"}, {&l.Dropped, "Dropped frames"},
	} {
		if *d.label == "" {
			*d.label = d.def
		}
	}
	return l
}

// SessionView dials a server once it knows its size, shows a connecting
// indicator, renders View with an optional Overlay while connected, and
// displays errors with Reconnect (and Close when OnClose is set).
type SessionView struct {
	// Dial opens the byte stream to the server.
	Dial func(ctx context.Context) (io.ReadWriteCloser, error)
	// Decoders decodes the server's picture; nil uses MediaDecoders().
	Decoders Decoders
	// Codec forces the picture's codec, as in Config.
	Codec string
	// Describe formats a connection or session error on the UI goroutine;
	// handshake is true before the session starts. Nil uses default English
	// descriptions.
	Describe func(err error, handshake bool) string
	// Labels overrides the default English UI labels.
	Labels SessionLabels
	// OnState, when set, is called on the UI goroutine when the session state
	// changes.
	OnState func(state SessionState, s *Session)
	// OnAuth, when set, is called on the UI goroutine when the server requests
	// credentials for a locked desktop; respond through s.Authenticate. When
	// nil, SessionView shows an inline credential prompt overlay.
	OnAuth func(s *Session, req AuthRequest)
	// OnClose, when set, adds a Close button to the error view.
	OnClose func()
	// Overlay, when set, renders above View while connected.
	Overlay func(cx *core.Scope, s *Session) core.Node
	// ShowStats, when set and returning true, shows the session's Stats in
	// a corner above View.
	ShowStats func() bool
	// Shortcuts are the keys View leaves to the app rather than send to
	// the server, as View.Shortcuts.
	Shortcuts []string
	// PictureScale, when set, scales the picture's size relative to the view
	// by requesting a correspondingly smaller or larger server resolution.
	// Values <= 0 or nil default to 1.
	PictureScale func() float64
	// DisplaySize, when set, names the size the server's display is asked for
	// in place of PictureScale, as View's does.
	DisplaySize func(view core.Size) DisplaySize
	// InvertScroll, when set and returning true, negates mouse wheel deltas
	// sent to the server.
	InvertScroll func() bool
	// OneFingerScrolls, when set and returning true, makes touches act as on
	// a phone rather than hold the left button, as View's does.
	OneFingerScrolls func() bool
	// Trackpad, when set and returning true, makes the view a trackpad for
	// fingers, as View's does.
	Trackpad func() bool
	// Clipboard says which way the session keeps this end's clipboard and
	// the server's in step; both ways by default.
	Clipboard ClipboardMode
	// NoClipboard leaves the clipboards apart, as ClipboardOff does.
	NoClipboard bool
	// OnClipboard, when set, is called on the UI goroutine with what is
	// copied at the server, and leaves this end's clipboard to the app, as in
	// Config. Send this end's with the session's SendClipboard.
	OnClipboard func(c ClipboardContent)
	// ReceiveDir and NoReceiveFiles say where files the server sends go,
	// as in Config.
	ReceiveDir     func() (string, error)
	NoReceiveFiles bool
	// OnTransfer, when set, is called on the UI goroutine with the progress
	// of each file transfer: files dropped on the view or sent with the
	// session's SendFiles, which go to the server's drop folder, files the
	// server sends, and clipboard files either way. Cancel one with the
	// session's CancelTransfer.
	OnTransfer func(t Transfer)
	// OnClipboardSkip, when set, is called on the UI goroutine when a
	// clipboard copy's files stay behind as too large.
	OnClipboardSkip func(skip ClipboardSkip)
	// OnLimits, when set, is called on the UI goroutine as the server says what
	// of the session has no effect there, such as input to a desktop shared
	// for viewing only; it says nothing where all of it has. As a session
	// starts, nothing is known to be without effect.
	OnLimits func(l Limits)
	// OnDisplays, when set, is called on the UI goroutine each time the
	// server lists its displays and the one shown; choose another with the
	// session's SelectDisplay.
	OnDisplays func(list DisplayList)
	// NoAudio leaves the server's sound unplayed, as in Config.
	NoAudio bool
	// Muted, when set and returning true, silences the sound while the
	// session lasts, as the session's SetMuted does.
	Muted func() bool
	// PreferSharp, when set and returning true, has the server keep the
	// picture sharp on a link that falls behind, as the session's PreferSharp
	// does.
	PreferSharp func() bool
	// SaveData, when set and returning true, has the server send fewer and
	// smaller pictures, as the session's SaveData does.
	SaveData func() bool
	// PrivacyScreen, when set and returning true, has the server cover its
	// own displays, as the session's SetPrivacyScreen does. A session that
	// starts while it returns true asks again, so return false once OnPrivacy
	// hears PrivacyLifted.
	PrivacyScreen func() bool
	// OnPrivacy, when set, is called on the UI goroutine with what became of
	// PrivacyScreen, and when the server's cover goes by itself.
	OnPrivacy func(p Privacy)
	// ReadOnly, when set and returning true, runs the session read-only:
	// when true before connecting, the handshake announces CapReadOnly; while
	// connected on a controllable session, it toggles local read-only mode.
	ReadOnly func() bool
	// KeepDisplay leaves the server's displays in the modes they have, as in
	// Config, whatever size the view becomes; PictureScale then does nothing.
	KeepDisplay bool
	// DisplayFollows, when set, says in place of KeepDisplay whether the
	// server's display follows the view, and may change while the session
	// lasts, as View's does.
	DisplayFollows func() bool
	// Covered, when set, is how much of the view's bottom something covers,
	// such as a software keyboard, and moves the picture alone, as View's does.
	Covered func() core.Points
	// Fill, when set and returning true, opens a picture of another shape than
	// the view as large as fills it, as View's does.
	Fill   func() bool
	Style  core.Style
	Class  string
	TestID string
}

// sessionAttempt tracks one connection attempt so scope cleanup cancels dialing
// or closes the established session without racing Connect.
type sessionAttempt struct {
	mu          sync.Mutex
	gone        bool
	session     *Session
	pendingAuth *AuthRequest
	cancel      context.CancelFunc
}

func (a *sessionAttempt) isGone() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gone
}

// keep hands s to the attempt, or closes it when the attempt has ended. It
// also returns any AuthRequest that arrived before keep ran.
func (a *sessionAttempt) keep(s *Session) (bool, *AuthRequest) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gone {
		go s.Close()
		return false, nil
	}
	a.session = s
	pending := a.pendingAuth
	a.pendingAuth = nil
	return true, pending
}

func (a *sessionAttempt) onAuth(req AuthRequest, deliver func(s *Session, req AuthRequest)) {
	a.mu.Lock()
	if a.gone {
		a.mu.Unlock()
		return
	}
	if a.session == nil {
		r := req
		a.pendingAuth = &r
		a.mu.Unlock()
		return
	}
	s := a.session
	a.mu.Unlock()
	deliver(s, req)
}

func (a *sessionAttempt) end() {
	a.mu.Lock()
	a.gone = true
	s := a.session
	a.mu.Unlock()
	a.cancel()
	if s != nil {
		go s.Close()
	}
}

// Render implements core.Node.
func (v SessionView) Render(cx *core.Scope) core.Node {
	attempt := core.NewSignal(cx, 0)

	baseStyle := v.Style
	if baseStyle.Background == 0 {
		baseStyle.Background = core.RGB(0x000000)
	}
	if baseStyle.FlexGrow == 0 && baseStyle.Width == (core.Length{}) && baseStyle.Height == (core.Length{}) {
		baseStyle.FlexGrow = 1
	}

	retry := func() {
		if v.OnState != nil {
			v.OnState(SessionWaiting, nil)
		}
		attempt.Update(func(n int) int { return n + 1 })
	}

	return core.View{
		Style:  baseStyle,
		Class:  v.Class,
		TestID: v.TestID,
		Children: []core.Node{
			core.Dynamic(func(cx *core.Scope) core.Node {
				attempt.Get()
				return v.renderAttempt(cx, baseStyle.Background, retry)
			}),
		},
	}
}

func (v SessionView) renderAttempt(cx *core.Scope, bg core.Color, retry func()) core.Node {
	labels := v.Labels.withDefaults()
	describe := v.Describe
	if describe == nil {
		describe = defaultDescribe
	}

	state := core.NewSignal(cx, SessionWaiting)
	session := core.NewSignal[*Session](cx, nil)
	authReq := core.NewSignal[*AuthRequest](cx, nil)
	why := core.NewSignal(cx, "")
	ctx, cancel := context.WithCancel(context.Background())
	a := &sessionAttempt{cancel: cancel}
	cx.Cleanup(a.end)

	notify := func(st SessionState, s *Session) {
		if v.OnState != nil {
			v.OnState(st, s)
		}
	}

	deliverAuth := func(s *Session, req AuthRequest) {
		cx.Post(func() {
			if a.isGone() {
				return
			}
			if v.OnAuth != nil {
				v.OnAuth(s, req)
				return
			}
			r := req
			authReq.Set(&r)
		})
	}

	end := func(msg string) {
		cx.Batch(func() {
			authReq.Set(nil)
			why.Set(msg)
			state.Set(SessionEnded)
		})
		notify(SessionEnded, nil)
	}

	start := func(size core.Size) {
		keep := v.KeepDisplay
		if v.DisplayFollows != nil {
			keep = !core.Untracked(cx, v.DisplayFollows)
		}
		ask := core.Untracked(cx, func() DisplaySize {
			return askedSize(size, float64(cx.Env().PixelRatio()), v.PictureScale, v.DisplaySize)
		})
		cfg := Config{
			Decoders: v.Decoders,
			Codec:    v.Codec,
			OnAuth: func(req AuthRequest) {
				a.onAuth(req, deliverAuth)
			},
			Scale:          ask.Scale,
			Width:          ask.Width,
			Height:         ask.Height,
			Clipboard:      v.Clipboard,
			NoClipboard:    v.NoClipboard,
			ReceiveDir:     v.ReceiveDir,
			NoReceiveFiles: v.NoReceiveFiles,
			NoAudio:        v.NoAudio,
			ReadOnly:       v.ReadOnly != nil && core.Untracked(cx, v.ReadOnly),
			KeepDisplay:    keep,
		}
		if v.OnTransfer != nil {
			cfg.OnTransfer = func(t Transfer) {
				cx.Post(func() {
					if !a.isGone() {
						v.OnTransfer(t)
					}
				})
			}
		}
		if v.OnLimits != nil {
			cfg.OnLimits = func(l Limits) {
				cx.Post(func() {
					if !a.isGone() {
						v.OnLimits(l)
					}
				})
			}
		}
		if v.OnDisplays != nil {
			cfg.OnDisplays = func(list DisplayList) {
				cx.Post(func() {
					if !a.isGone() {
						v.OnDisplays(list)
					}
				})
			}
		}
		if v.OnPrivacy != nil {
			cfg.OnPrivacy = func(p Privacy) {
				cx.Post(func() {
					if !a.isGone() {
						v.OnPrivacy(p)
					}
				})
			}
		}
		if v.OnClipboard != nil {
			cfg.OnClipboard = func(c ClipboardContent) {
				cx.Post(func() {
					if !a.isGone() {
						v.OnClipboard(c)
					}
				})
			}
		}
		if v.OnClipboardSkip != nil {
			cfg.OnClipboardSkip = func(skip ClipboardSkip) {
				cx.Post(func() {
					if !a.isGone() {
						v.OnClipboardSkip(skip)
					}
				})
			}
		}
		state.Set(SessionConnecting)
		notify(SessionConnecting, nil)

		if v.Dial == nil {
			end(describe(errors.New("client: SessionView.Dial is nil"), true))
			return
		}

		go func() {
			s, err := dialSession(ctx, v.Dial, cfg)
			if err != nil {
				if ctx.Err() == nil && !a.isGone() {
					cx.Post(func() {
						if !a.isGone() {
							end(describe(err, true))
						}
					})
				}
				return
			}
			kept, pendingAuth := a.keep(s)
			if !kept {
				return
			}
			cx.Post(func() {
				if a.isGone() {
					return
				}
				cx.Batch(func() {
					session.Set(s)
					state.Set(SessionConnected)
				})
				notify(SessionConnected, s)
				if pendingAuth != nil {
					if v.OnAuth != nil {
						v.OnAuth(s, *pendingAuth)
					} else {
						r := *pendingAuth
						authReq.Set(&r)
					}
				}
			})
			<-s.Done()
			if !a.isGone() {
				err := s.Err()
				cx.Post(func() {
					if !a.isGone() {
						end(describe(err, false))
					}
				})
			}
		}()
	}

	return core.View{
		Style: core.Style{FlexGrow: 1, Background: bg},
		OnLayout: func(b core.Bounds) {
			if state.GetUntracked() == SessionWaiting && b.Size.Width > 0 && b.Size.Height > 0 {
				start(b.Size)
			}
		},
		Children: []core.Node{
			core.Show{
				When: func() bool { return state.Get() == SessionConnected },
				Then: func(cx *core.Scope) core.Node {
					s := session.GetUntracked()
					if v.Muted != nil {
						cx.Effect(func() { s.SetMuted(v.Muted()) })
					}
					if v.PreferSharp != nil && s.CanPreferSharp() {
						// A session that is ending needs no answer.
						cx.Effect(func() { _ = s.PreferSharp(v.PreferSharp()) })
					}
					if v.SaveData != nil && s.CanSaveData() {
						cx.Effect(func() { _ = s.SaveData(v.SaveData()) })
					}
					if v.PrivacyScreen != nil && s.CanPrivacyScreen() {
						asked := false
						cx.Effect(func() {
							// A session starts without one.
							if on := v.PrivacyScreen(); on || asked {
								asked = true
								_ = s.SetPrivacyScreen(on)
							}
						})
					}
					view := View{
						Session:          s,
						PictureScale:     v.PictureScale,
						InvertScroll:     v.InvertScroll,
						OneFingerScrolls: v.OneFingerScrolls,
						Trackpad:         v.Trackpad,
						DisplayFollows:   v.DisplayFollows,
						DisplaySize:      v.DisplaySize,
						Covered:          v.Covered,
						Fill:             v.Fill,
						ReadOnly:         v.ReadOnly,
						Shortcuts:        v.Shortcuts,
						TestID:           "session",
						Style:            core.Style{FlexGrow: 1, Background: bg},
					}
					nodes := core.Group{view}
					if v.Overlay != nil {
						nodes = append(nodes, v.Overlay(cx, s))
					}
					if v.ShowStats != nil {
						nodes = append(nodes, core.Show{
							When: v.ShowStats,
							Then: func(cx *core.Scope) core.Node { return statsOverlay(cx, s, labels) },
						})
					}
					nodes = append(nodes, core.Dynamic(func(cx *core.Scope) core.Node {
						req := authReq.Get()
						if req == nil {
							return nil
						}
						return sessionAuthOverlay(cx, s, *req, func() { authReq.Set(nil) })
					}))
					return nodes
				},
			},
			core.Show{
				When: func() bool {
					p := state.Get()
					return p == SessionWaiting || p == SessionConnecting
				},
				Then: func(cx *core.Scope) core.Node {
					return sessionCentered(
						ui.Spinner{Size: 24},
						core.Text{Content: labels.Connecting, Style: core.Style{FontSize: 13, FontWeight: ui.Regular, Color: core.ColorTextMuted}},
					)
				},
			},
			core.Show{
				When: func() bool { return state.Get() == SessionEnded },
				Then: func(cx *core.Scope) core.Node {
					return sessionEndedView(cx, why.GetUntracked(), labels, retry, v.OnClose)
				},
			},
		},
	}
}

// dialSession opens a stream with dial and starts a session on it, closing the
// stream if ctx is canceled before Connect finishes.
func dialSession(ctx context.Context, dial func(context.Context) (io.ReadWriteCloser, error), cfg Config) (*Session, error) {
	st, err := dial(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = st.Close() })
	s, err := Connect(st, cfg)
	stop()
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	return s, nil
}

func sessionEndedView(cx *core.Scope, msg string, labels SessionLabels, retry, onClose func()) core.Node {
	colors := ui.ColorsOf(cx)
	var buttons []core.Node
	if onClose != nil {
		buttons = append(buttons, ui.Button{Variant: ui.ButtonSecondary, Text: labels.Close, OnPress: onClose})
	}
	buttons = append(buttons, ui.Button{Variant: ui.ButtonPrimary, Text: labels.Reconnect, OnPress: retry})

	return core.View{
		StyleFunc: func() core.Style { return core.Style{Background: colors.Background()} },
		Style:     core.Style{FlexGrow: 1},
		Children: []core.Node{
			sessionCentered(
				core.Text{
					Content:    msg,
					TestID:     "why",
					Selectable: core.SelectableOn,
					Style: core.Style{
						FontSize:   15,
						FontWeight: ui.Semibold,
						TextAlign:  core.TextAlignCenter,
						MaxWidth:   core.Pt(560),
					},
					StyleFunc: func() core.Style { return core.Style{Color: colors.Text()} },
				},
				core.View{
					Style:    core.Style{Direction: core.Row, Gap: 8, Margin: core.Edges{Top: 8}},
					Children: buttons,
				},
			),
		},
	}
}

func sessionCentered(children ...core.Node) core.Node {
	return core.View{
		Style: core.Style{
			FlexGrow:       1,
			AlignItems:     core.AlignCenter,
			JustifyContent: core.JustifyCenter,
			Gap:            12,
			Padding:        core.All(24),
		},
		Children: children,
	}
}

func sessionAuthOverlay(cx *core.Scope, s *Session, req AuthRequest, dismiss func()) core.Node {
	colors := ui.ColorsOf(cx)
	username := core.NewSignal(cx, "")
	password := core.NewSignal(cx, "")

	submit := func() {
		u, p := username.GetUntracked(), password.GetUntracked()
		dismiss()
		_ = s.Authenticate(u, p)
	}
	cancel := func() {
		dismiss()
		_ = s.Authenticate("", "")
	}

	var fields []core.Node
	fields = append(fields, core.Text{Content: "Unlock Remote Screen", Style: core.Style{FontSize: 15, FontWeight: ui.Semibold, Color: core.ColorText}})
	if req.Message != "" {
		fields = append(fields, core.Text{
			Content: req.Message,
			TestID:  "auth-message",
			Style:   core.Style{FontSize: 13},
			StyleFunc: func() core.Style {
				return core.Style{Color: colors.Muted()}
			},
		})
	}
	if req.NeedUsername {
		fields = append(fields, ui.Input{
			TestID:        "auth-username",
			Placeholder:   "Username",
			AutoFocus:     true,
			NoAutoCorrect: true,
			Value:         username.Get,
			OnChange:      username.Set,
			OnSubmit:      func(string) { submit() },
		})
	}
	fields = append(fields, ui.Input{
		TestID:        "auth-password",
		Placeholder:   "Password",
		Masked:        true,
		AutoFocus:     !req.NeedUsername,
		NoAutoCorrect: true,
		Value:         password.Get,
		OnChange:      password.Set,
		OnSubmit:      func(string) { submit() },
	})
	fields = append(fields, core.View{
		Style: core.Style{Direction: core.Row, JustifyContent: core.JustifyEnd, Gap: 8, Margin: core.Edges{Top: 4}},
		Children: []core.Node{
			ui.Button{Variant: ui.ButtonSecondary, Text: "Cancel", TestID: "auth-cancel", OnPress: cancel},
			ui.Button{Variant: ui.ButtonPrimary, Text: "Unlock", TestID: "auth-submit", OnPress: submit},
		},
	})

	return core.View{
		TestID: "auth-overlay",
		Style: core.Style{
			Position:       core.Absolute,
			Top:            core.Pt(0),
			Right:          core.Pt(0),
			Bottom:         core.Pt(0),
			Left:           core.Pt(0),
			AlignItems:     core.AlignCenter,
			JustifyContent: core.JustifyCenter,
			Background:     core.RGBA(0x000000, 0.6),
			Padding:        core.All(24),
		},
		Children: []core.Node{
			core.View{
				Style: core.Style{
					Width:        core.Pt(320),
					Gap:          10,
					Padding:      core.All(16),
					CornerRadius: ui.RadiusDialog,
					BorderWidth:  1,
				},
				StyleFunc: func() core.Style {
					return core.Style{
						Background:  colors.Surface(),
						BorderColor: colors.Line(),
					}
				},
				Children: fields,
			},
		},
	}
}

func defaultDescribe(err error, handshake bool) string {
	if err == nil {
		return "The session ended."
	}
	var closed *ClosedError
	var version *VersionError
	var forced *CodecError
	switch {
	case errors.As(err, &forced) && forced.Local:
		return "This device can't decode " + CodecName(forced.Codec) + "."
	case errors.As(err, &forced):
		return "The server can't encode " + CodecName(forced.Codec) + "."
	case errors.Is(err, ErrNoCodec):
		return "The server and this device have no video codec in common."
	case errors.As(err, &closed) && handshake:
		return "The server refused the session: " + closed.Reason
	case errors.As(err, &closed):
		return "The server ended the session: " + closed.Reason
	case errors.As(err, &version):
		return "The server runs an incompatible protocol version."
	case errors.Is(err, ErrTimeout):
		return "The server stopped answering."
	case isConnectionLost(err):
		return "The connection was lost."
	case handshake:
		return "Couldn't start a session: " + err.Error()
	default:
		return "The session ended: " + err.Error()
	}
}

func isConnectionLost(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, os.ErrClosed) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}
