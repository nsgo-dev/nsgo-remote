---
title: Go Library
description: Embed an NSGo Remote server with host.Host, a client view with client.SessionView, or build custom sessions on any io.ReadWriteCloser.
group: Go library
order: 1
---

NSGo Remote can be embedded directly in Go programs. The `host` and `server` packages do not import NSGo UI, so headless services can host desktops while NSGo apps embed `client.SessionView`.

## Quick start

Start a server with `host.Host` and display it inside an NSGo view with `client.SessionView`:

```go
package main

import (
	"context"
	"io"
	"net"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/host"
)

func startServer() (*host.Host, error) {
	h := &host.Host{}
	if err := h.Start(host.DefaultAddress); err != nil {
		return nil, err
	}
	return h, nil
}

func remoteView() client.SessionView {
	return client.SessionView{
		Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", "10.0.0.2:47100")
		},
	}
}
```

## Serving with `host.Host`

A zero `host.Host` is ready to use. Call `Start(address)` to listen on TCP (default `host.DefaultAddress`, `"127.0.0.1:47100"`), or `Serve(ctx, stream, remoteAddr)` to serve an already-open stream. Call `Stop()` to stop listening, end active sessions, and restore any modified display. It returns once the desktop has back what a session borrowed, such as the user's input method on GNOME, so the process may exit right after.

| Field | Purpose |
| --- | --- |
| `MaxSessions` | Concurrent session limit: `0` defaults to `1`, positive values cap sessions, negative values allow unlimited viewers alongside at most one controller. |
| `ReadOnly` | Enforces read-only mode on every session. |
| `NoVirtualDisplay` | Uses the closest physical display mode instead of adding a virtual display (macOS/Hyprland). |
| `KeepDisplay` | Leaves the displays in their current modes instead of following the client's view. |
| `NoAudio`, `NoClipboard`, `NoFiles` | Disables sound capture, clipboard sync, or client file drops. |
| `DropDir`, `TempDir`, `AdjustFile` | Customizes where dropped files and clipboard temp files are written, and adjusts ownership/permissions on received files. |
| `SendSAS` | Handles a client's Ctrl+Alt+Del (`SendSAS`) request instead of the platform injector. |
| `PrivacyText` | What the privacy screen says on the server's displays. A program without NSGo runs its server inside `host.RunMain` so macOS can show it. |
| `OnPrivacyStuck` | Called when the privacy screen stays up seconds after it was to go, because the app's main thread is stuck: end the process, as nothing else shows the displays. `host.RunMain` does it by itself. |
| `Platform` | Replaces the system capture, encoder, injector, cursor, and display backends. |
| `OnChange`, `OnError`, `OnDisplayError`, `OnTransfer` | Callbacks for host state changes, session errors, display-follow errors, and file transfer progress. |

Runtime methods include `State()`, `Sessions()`, `EndSession()`, `EndSessionByID(id)`, `Displays()`, `SelectDisplay(id)`, `SendFiles(paths)`, and `CancelTransfer(id)`.

## Embedding `client.SessionView`

`client.SessionView` implements `core.Node`. It waits for its first non-zero layout size, dials the server, shows a connecting indicator, renders the live session with optional overlays, prompts for credentials when a Mac is locked, and displays errors with Reconnect and Close actions. An app that connects again by itself can show the last picture, which `Session.Picture` returns, until then.

| Field | Purpose |
| --- | --- |
| `Dial` | Opens the byte stream to the server. |
| `Decoders`, `Codec` | Custom decoders (`nil` uses `MediaDecoders()`) and optional forced codec name (e.g. `"hevc"`). |
| `ReadOnly` | Reactive getter toggling read-only mode (before connecting, announces read-only in the handshake; while connected, toggles local read-only). |
| `Clipboard`, `NoClipboard` | Controls clipboard direction (`ClipboardBoth`, `ClipboardClientToServer`, `ClipboardServerToClient`, `ClipboardOff`). |
| `OnClipboard` | Hears what is copied at the server and leaves this end's clipboard to the app, which sends its own with `Session.SendClipboard`. |
| `NoAudio`, `Muted` | Disables audio negotiation or mutes playback reactively. |
| `ReceiveDir`, `NoReceiveFiles` | Sets where server-sent files are saved (defaults to Downloads on desktop). |
| `OneFingerScrolls` | On a touch screen, makes touches act as on a phone: one finger scrolls, or moves a picture larger than the view until its edge, a flick goes on by itself, and a finger held still drags as it moves and right-clicks as it lifts. |
| `Trackpad` | Makes a touch screen a trackpad: one finger moves the server's pointer, a tap clicks where it is, a finger that first held still drags, and two scroll or right-click there. It may change during a session. |
| `KeepDisplay`, `DisplayFollows` | Leaves the server's display in its own mode, or says so reactively: switching during a session gives the display its mode back, or has it follow the view. |
| `Covered` | How much of the view's bottom a keyboard and its bar cover. The picture moves to keep the place last tapped in sight, and the server's display keeps its size. |
| `Fill` | Opens a picture of another shape than the view as large as fills it, as a monitor's on a phone held upright. |
| `DisplaySize` | Names the size and scale to ask the server's display for, from the view's size in points, in place of `PictureScale`. |
| `PictureScale`, `InvertScroll` | Scales requested server resolution relative to the view, or inverts wheel direction. |
| `PreferSharp` | On a link that falls behind, sends fewer pictures instead of blurrier ones. |
| `SaveData` | Has the server send fewer pictures at a lower bit rate, also where the link would carry more. |
| `PrivacyScreen`, `OnPrivacy` | Covers the server's own displays while true, and hears whether they are, or that somebody there lifted the cover by holding Esc. Only macOS servers have a cover. |
| `ShowStats`, `Overlay`, `Shortcuts` | Toggles the statistics overlay, renders custom nodes above the picture, and reserves keyboard shortcuts for the host app. |
| `Labels`, `Describe` | Overrides default English UI strings and error descriptions. |
| `OnLimits` | Hears what has no effect at the server: input, where a Linux desktop's user shares the screen for viewing only, and sizes, there too or where no other mode can be set. Servers from before it say nothing. |
| `OnState`, `OnAuth`, `OnClose`, `OnDisplays`, `OnTransfer`, `OnClipboardSkip` | UI-goroutine callbacks for lifecycle, locked-screen auth, display lists, and file/clipboard events. |

### On a phone

Let the view reach under the keyboard and say how much that covers, rather than shrink it, so that only turning the phone changes the server's display:

```go
view.OneFingerScrolls = func() bool { return true }
view.Trackpad = trackpad.Get        // a *core.Signal[bool]
view.DisplayFollows = fitsPhone.Get // false: as the computer has it
view.Fill = func() bool { return true }
view.DisplaySize = func(view core.Size) client.DisplaySize {
	w, h := float64(view.Width)*1.3, float64(view.Height)*1.3
	return client.DisplaySize{Width: int(w) * 2, Height: int(h) * 2, Scale: 2}
}
view.OnLimits = func(l client.Limits) {
	watching.Set(l.NoInput)    // shared for viewing only
	canResize.Set(!l.NoResize) // else do not offer to fit the phone
}
view.Covered = func() core.Points { return max(0, keyboardHeight()-safeBottom()) }
```

The scale is 2 whatever the phone's own, since some systems take whole scales only. A server that can add a virtual display gives the upright size, and any other its closest mode.

## Custom transports (`io.ReadWriteCloser`)

NSGo Remote does not require TCP. Any reliable, ordered `io.ReadWriteCloser` works—such as a TLS connection, an SSH channel, a QUIC stream, a Unix domain socket, or an in-memory `net.Pipe`:

```go
// Server side
err := h.Serve(ctx, stream, "peer-name")

// Client side
view := client.SessionView{
	Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
		return openCustomStream(ctx)
	},
}
```

## Lower-level sessions

When you need custom capture/injection pipelines or a custom client lifecycle outside `host.Host` and `client.SessionView`, use the session packages directly:

- **`server.New(server.Config{...})`**: Create a `*server.Server` with your own `Capturer`, `Encoders`, `Injector`, `Display`, `Cursor`, `Audio`, `Clipboard`, and `Files` implementations, then call `Serve(ctx, stream)` or `ServeWith(ctx, stream, server.SessionOptions{...})`.
- **`client.Connect(stream, client.Config{...})`**: Run the handshake and get a `*client.Session` directly. Render it through `client.View` or a custom `client.Presenter`, and call methods such as `SelectDisplay`, `SendFiles`, `CancelTransfer`, `SetMuted`, `SetReadOnly`, `SetKeepDisplay`, `ResizeDisplay`, `Authenticate`, or `SendSAS`.

See [ARCHITECTURE.md](../../../ARCHITECTURE.md) and [Protocol](../../../docs/architecture/protocol.md) for package boundaries and wire rules.
