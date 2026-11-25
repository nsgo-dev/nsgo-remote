package main

import (
	"context"
	"math"
	"sync"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"
	"github.com/oneo-me/nsgo-remote/app/locales"
	"github.com/oneo-me/nsgo-remote/client"
)

// decoders are the sessions' decoders, NSGo Media's when nil. Tests
// replace them.
var decoders client.Decoders

// openSession opens c's session window, or shows the one already open.
func openSession(app *core.Scope, c Connection) {
	desktop.OpenWindow(app, desktop.WindowOptions{Title: c.Name, Key: "session:" + c.ID, Width: 1280, Height: 800},
		func(cx *core.Scope) core.Node { return SessionWindow(cx, c) })
}

// SessionWindow shows c's session under a bar to toggle full screen and to
// disconnect, which closes the window, as closing it disconnects.
func SessionWindow(cx *core.Scope, c Connection) core.Node {
	colors := ui.ColorsOf(cx)
	attempt := core.NewSignal(cx, 0)
	bar := core.View{
		Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8, Padding: core.Symmetric(6, 10), FlexShrink: 0},
		StyleFunc: func() core.Style {
			return core.Style{Background: colors.Surface(), Borders: core.Edges{Bottom: 1}, BorderColors: core.EdgeColors{Bottom: colors.Line()}}
		},
		Children: []core.Node{
			ui.Text(c.Name, 13, ui.Semibold, colors.Text),
			ui.Spacer{},
			ui.Button{
				Variant:  ui.ButtonGhost,
				Size:     ui.SizeSmall,
				TestID:   "fullscreen",
				TextFunc: func() string { return fullScreenText(cx) },
				Icon: func() *core.SVG {
					if desktop.FullScreen(cx) {
						return lucide.Minimize()
					}
					return lucide.Maximize()
				},
				OnPress: func() { desktop.ToggleFullScreen(cx) },
			},
			ui.Button{Variant: ui.ButtonGhost, Size: ui.SizeSmall, Text: locales.Disconnect(cx), Icon: lucide.Unplug,
				OnPress: func() { desktop.CurrentWindow(cx).Close() }},
		},
	}
	return core.View{Style: core.Style{FlexGrow: 1, FlexShrink: 1}, Children: []core.Node{
		bar,
		core.Dynamic(func(cx *core.Scope) core.Node {
			attempt.Get()
			return sessionArea(cx, c, func() { attempt.Update(func(n int) int { return n + 1 }) },
				func() { desktop.CurrentWindow(cx).Close() }, nil)
		}),
	}}
}

func fullScreenText(cx *core.Scope) string {
	if desktop.FullScreen(cx) {
		return locales.ExitFullScreen(cx)
	}
	return locales.FullScreen(cx)
}

// phase is where a session attempt is.
type phase int

const (
	phaseWaiting phase = iota // for the area's first size
	phaseConnecting
	phaseConnected
	phaseEnded
)

// attempt is one try at a session, which the area's scope ends.
type attempt struct {
	mu      sync.Mutex
	gone    bool
	session *client.Session
	stream  stream
	cancel  context.CancelFunc
}

// keep hands s to the attempt, or closes it when the attempt is gone.
func (a *attempt) keep(s *client.Session, st stream) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gone {
		go s.Close()
		return false
	}
	a.session, a.stream = s, st
	return true
}

func (a *attempt) end() {
	a.mu.Lock()
	a.gone = true
	s := a.session
	a.mu.Unlock()
	a.cancel()
	if s != nil {
		go s.Close()
	}
}

// sessionArea connects once it knows its size, then shows the session with
// what over adds above it, or why it could not start or why it ended,
// offering to retry or close.
func sessionArea(cx *core.Scope, c Connection, retry, leave func(), over func(cx *core.Scope, s *client.Session) core.Node) core.Node {
	colors := ui.ColorsOf(cx)
	state := core.NewSignal(cx, phaseWaiting)
	session := core.NewSignal[*client.Session](cx, nil)
	why := core.NewSignal(cx, message{})
	ctx, cancel := context.WithCancel(context.Background())
	a := &attempt{cancel: cancel}
	cx.Cleanup(a.end)

	end := func(m message) {
		cx.Batch(func() {
			why.Set(m)
			state.Set(phaseEnded)
		})
	}
	start := func(size core.Size) {
		scale := float64(cx.Env().PixelRatio())
		if scale <= 0 {
			scale = 1
		}
		cfg := client.Config{Decoders: decoders, Scale: scale,
			Width: int(math.Round(float64(size.Width) * scale)), Height: int(math.Round(float64(size.Height) * scale))}
		state.Set(phaseConnecting)
		go func() {
			s, st, err := dial(ctx, c, cfg)
			if err != nil {
				if ctx.Err() == nil {
					cx.Post(func() { end(describe(cx, err, true)) })
				}
				return
			}
			if !a.keep(s, st) {
				return
			}
			cx.Post(func() {
				cx.Batch(func() {
					session.Set(s)
					state.Set(phaseConnected)
				})
			})
			<-s.Done()
			if err := s.Err(); err != nil {
				err = st.explain(err)
				cx.Post(func() { end(describe(cx, err, false)) })
			}
		}()
	}

	return core.View{
		Style: core.Style{FlexGrow: 1, FlexShrink: 1, Background: core.RGB(0x000000)},
		OnLayout: func(b core.Bounds) {
			if state.GetUntracked() == phaseWaiting && b.Size.Width > 0 && b.Size.Height > 0 {
				start(b.Size)
			}
		},
		Children: []core.Node{
			core.Show{
				When: func() bool { return state.Get() == phaseConnected },
				Then: func(cx *core.Scope) core.Node {
					s := session.GetUntracked()
					view := client.View{Session: s, TestID: "session", Style: core.Style{FlexGrow: 1, FlexShrink: 1}}
					if over == nil {
						return view
					}
					return core.Group{view, over(cx, s)}
				},
			},
			core.Show{
				When: func() bool { p := state.Get(); return p == phaseWaiting || p == phaseConnecting },
				Then: func(cx *core.Scope) core.Node {
					return centered(
						ui.Spinner{Size: 24},
						ui.Text(locales.Connecting(cx, c.Name), 13, ui.Regular, colors.Muted),
					)
				},
			},
			core.Show{
				When: func() bool { return state.Get() == phaseEnded },
				Then: func(cx *core.Scope) core.Node { return ended(cx, why.GetUntracked(), retry, leave) },
			},
		},
	}
}

// dial opens c's stream and starts a session on it, closing the stream
// when ctx ends first.
func dial(ctx context.Context, c Connection, cfg client.Config) (*client.Session, stream, error) {
	st, err := openStream(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { st.Close() })
	s, err := client.Connect(st, cfg)
	stop()
	if err != nil {
		st.Close()
		return nil, nil, st.explain(err)
	}
	return s, st, nil
}

// ended says why the session could not start or ended, with what the
// command wrote to standard error.
func ended(cx *core.Scope, m message, retry, leave func()) core.Node {
	colors := ui.ColorsOf(cx)
	children := []core.Node{
		core.Text{Content: m.Title, TestID: "why", Selectable: core.SelectableOn,
			Style:     core.Style{FontSize: 15, FontWeight: ui.Semibold, TextAlign: core.TextAlignCenter, MaxWidth: core.Pt(560)},
			StyleFunc: func() core.Style { return core.Style{Color: colors.Text()} }},
	}
	if m.Detail != "" {
		children = append(children, core.Text{Content: m.Detail, TestID: "detail", Selectable: core.SelectableOn,
			Style:     ui.TypeCode.Merge(core.Style{MaxWidth: core.Pt(640)}),
			StyleFunc: func() core.Style { return core.Style{Color: colors.Muted()} }})
	}
	children = append(children, core.View{Style: core.Style{Direction: core.Row, Gap: 8, Margin: core.Edges{Top: 8}}, Children: []core.Node{
		ui.Button{Variant: ui.ButtonSecondary, Text: locales.Close(cx), OnPress: leave},
		ui.Button{Variant: ui.ButtonPrimary, Text: locales.Reconnect(cx), OnPress: retry},
	}})
	return core.View{StyleFunc: func() core.Style { return core.Style{Background: colors.Background()} },
		Style: core.Style{FlexGrow: 1}, Children: []core.Node{centered(children...)}}
}

// centered stacks children in the middle of the space it fills.
func centered(children ...core.Node) core.Node {
	return core.View{
		Style:    core.Style{FlexGrow: 1, FlexShrink: 1, AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter, Gap: 12, Padding: core.All(24)},
		Children: children,
	}
}
