<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/banner/en-dark.webp">
    <img src=".github/banner/en-light.webp" alt="NSGo Remote: Low-latency remote desktop over your own tunnel" width="100%">
  </picture>
</p>

<p align="center">
  <strong>English</strong> |
  <a href="docs/readme/README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <a href="https://github.com/oneo-me"><img alt="GitHub" src="https://img.shields.io/badge/GitHub-oneo--me-181717?logo=github&logoColor=white"></a>
  <a href="https://oneo.me"><img alt="Blog" src="https://img.shields.io/badge/Blog-oneo.me-0969da"></a>
  <a href="https://x.com/oneo666"><img alt="X" src="https://img.shields.io/badge/X-%40oneo666-000000?logo=x&logoColor=white"></a>
  <a href="https://github.com/sponsors/oneo-me"><img alt="GitHub Sponsors" src="https://img.shields.io/badge/GitHub%20Sponsors-ea4aaa?logo=githubsponsors&logoColor=white"></a>
</p>

<p align="center">
  A low-latency remote desktop for <a href="https://github.com/nsgo-dev/nsgo">NSGo</a>, over the VPN or tunnel you already have. The server's display follows the size of the window you watch it in, exactly on macOS and Hyprland through a virtual display, and returns to its old mode when you leave.
</p>

## Features

- One app: connect from Windows, macOS, Linux and iOS, and share a Windows, macOS or Linux desktop, on GNOME, KDE, X11 or a wlroots compositor such as Hyprland, by turning on its server in settings.
- Hardware video encoding and decoding, with the cursor drawn by the client.
- The server's resolution follows the controlling client's window, restored when the session ends.
- Read-only mode and multi-client sharing: view a screen without sending input or changing its display, lock a server to read-only, or share one screen with multiple viewers at once.
- No accounts or relays: connect by IP address and port through the VPN or tunnel you already have.
- The clipboard follows across, text, images and files, both ways or one way as each connection sets, and files of any size go both ways: dropped on or picked in the session to the server's desktop, and sent from the server's tray to the client's downloads.
- Closing the window keeps the app, and its server, running in the tray.
- A Go library to put a server or client session into your own NSGo app.

## Install

Build the packages with [Go](https://go.dev/dl/) 1.27.5 or later: `cd app && go tool nsgo build` writes a disk image for macOS, an installer for Windows, and Debian and Arch packages and an AppImage for Linux to `app/dist/releases`. Each carries NSGo Media's FFmpeg libraries and their licenses in `THIRD_PARTY_NOTICES.txt`.

## Use

- **Connect.** Add a connection with a name, IP address and port (47100 unless changed), then connect. Each session opens in its own window and can go full screen.
- **Read-only viewing.** Enable Read-only on a saved connection to view without sending input, or toggle it in the session bar or View menu whenever the server allows control.
- **Watch the link.** The session's View menu, Statistics, or Ctrl+Alt+Shift+S (Control+Option+Shift+S on a Mac) shows the round trip, latency, frame rate, bit rate, codec and dropped frames.
- **Share this computer.** Turn on Allow remote control in settings and set its listen address (such as `0.0.0.0` or your VPN address; default `127.0.0.1`). Enable Read-only mode to share view-only, or Allow multiple connections for concurrent viewers.
- **Open the port.** Let the server's port through your firewall. On macOS, grant the app Screen Recording, and Accessibility when remote control is enabled, when it asks.
- **Send files.** Drop files and folders on the session or choose Send files in its bar; they arrive on the server's desktop. The server's tray sends files to the connected client's downloads. Transfers show their progress where they started, with a way to cancel.
- **Keep it running.** Closing the window keeps the server running in the tray, whose menu lists connected clients, disconnects one or all of them, and quits; Start at sign-in starts the app there.

The [requirements](docs/requirements.md) say what the final version holds; planned work is tracked in [GitHub Issues](https://github.com/oneo-me/nsgo-remote/issues).

## Library

`host.Host` serves this computer, on TCP with `Start` or on any `io.ReadWriteCloser` with `Serve`, and `client.SessionView` shows a server in an NSGo view over the stream its `Dial` opens:

```go
h := &host.Host{}
err := h.Start(host.DefaultAddress) // or h.Serve(ctx, stream, "peer")

client.SessionView{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", "10.0.0.2:47100")
}}
```

`server` and `client.Connect` are the sessions underneath, for other hosts and views.

## Development

From the repository root:

```sh
go tool nsgo check              # vet every package
go tool nsgo test               # every package's tests
NSGO_REMOTE_MACOS=1 go test ./host ./internal/audio ./internal/clipboard -run MacOS  # on a Mac: type into TextEdit, change the display's mode, add a virtual display, capture sound and use the pasteboard
set NSGO_REMOTE_WINDOWS=1 && go test ./host ./client ./internal/clipboard -run Windows  # on Windows, in the desktop's session with NSGO_MEDIA_FFMPEG naming NSGo Media's FFmpeg: type into a window, stream the desktop, change the display's mode, use the clipboard and drop a file on the Desktop
go run ./drivers/winhid/cmd/winhid install  # on Windows, elevated: install the optional HID driver the server then injects through (uninstall, status)
drivers\winhid\driver\build.cmd  # on Windows with the WDK: rebuild the driver package into drivers/winhid/amd64
NSGO_REMOTE_LINUX=1 go test ./host ./client ./internal/clipboard -run Linux  # on Hyprland with NSGO_MEDIA_FFMPEG naming NSGo Media's FFmpeg: type and click into foot, stream the desktop, change the output's mode, add a headless output and use the clipboard
NSGO_REMOTE_X11=1 go test ./host ./internal/clipboard -run X11  # on the X11 display DISPLAY names, with NSGO_MEDIA_FFMPEG naming NSGo Media's FFmpeg: inject into windows, stream the display, change the primary output's mode (which Xvfb cannot) and use the clipboard, with xclip where installed
NSGO_REMOTE_PORTAL=1 go test ./host -run Portal  # on GNOME or KDE with NSGO_MEDIA_FFMPEG naming NSGo Media's FFmpeg: share the desktop once in the portal's dialog, then type and click into foot, stream the desktop and change the monitor's mode
NSGO_REMOTE_LATENCY=10.0.0.2:47100 go test ./client -run TestLatency -v  # with NSGO_MEDIA_FFMPEG naming NSGo Media's FFmpeg: measure a server's capture-to-drawn latency while its screen changes
NSGO_REMOTE_DRAW_SERVE=127.0.0.1:47188 go test ./client -run TestDrawServe  # with NSGO_MEDIA_FFMPEG: serve a 4K picture changing at 60 fps (NSGO_REMOTE_DRAW_SIZE for others) until stopped
go tool nsgo test -target macos -run TestDrawCost -env NSGO_REMOTE_DRAW=127.0.0.1:47188 -env NSGO_MEDIA_FFMPEG=… ./client  # draw it on the GPU, then through core.Image, and report the client's CPU and latency
cd app && go tool nsgo dev      # run NSGo Remote, a module of its own; check and test it there too
cd app && go tool nsgo build -target ios  # an iPhone package, FFmpeg's frameworks included
cd app && NSGO_REMOTE_ADDRESS=127.0.0.1:47100 go tool nsgo test -run TestRemote  # wait for the picture of a server turned on in its app's settings; with -target ios_simulator, -env passing it and NSGO_MEDIA_FFMPEG naming the unpacked simulator frameworks, TestRemoteInput types into the server and taps it
```

See [ARCHITECTURE.md](ARCHITECTURE.md) for the design and [AGENTS.md](AGENTS.md) for how to work on the project.

## License

Licensed under the [Apache License, Version 2.0](LICENSE). The FFmpeg libraries it uses come from NSGo Media under the LGPL 2.1 or later.

Unless you explicitly state otherwise, any contribution intentionally submitted for inclusion in the project by you, as defined in the Apache-2.0 license, shall be licensed under Apache-2.0, without any additional terms or conditions.
