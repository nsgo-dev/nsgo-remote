<p align="center">
  <img src="assets/icon.png" alt="NSGo Remote" width="128">
</p>

<h1 align="center">NSGo Remote</h1>

<p align="center">
  <strong>English</strong> |
  <a href="README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <a href="https://github.com/oneo-me"><img alt="GitHub" src="https://img.shields.io/badge/GitHub-oneo--me-181717?logo=github&logoColor=white"></a>
  <a href="https://oneo.me"><img alt="Blog" src="https://img.shields.io/badge/Blog-oneo.me-0969da"></a>
  <a href="https://x.com/oneo666"><img alt="X" src="https://img.shields.io/badge/X-%40oneo666-000000?logo=x&logoColor=white"></a>
  <a href="https://github.com/sponsors/oneo-me"><img alt="GitHub Sponsors" src="https://img.shields.io/badge/GitHub%20Sponsors-ea4aaa?logo=githubsponsors&logoColor=white"></a>
</p>

<p align="center">
  A low-latency remote desktop for <a href="https://github.com/nsgo-dev/nsgo">NSGo</a>, over the VPN or tunnel you already have. The server's display follows the size of the window you watch it in, and returns to its old mode when you leave.
</p>

## Status

In development: the protocol, the library's sessions, `client.View` with H.264 decoding, the macOS and Windows servers (capture, hardware H.264 encoding, cursor, input and display modes), input and display modes on Linux wlroots, and NSGo Remote on Windows, macOS, Linux and iOS, whose desktop builds carry the server behind a setting and keep it running in the tray, are built. The [requirements](docs/requirements.md) say what the final version does, and the [roadmap](docs/roadmap.md) the order it is built in.

## Features

- One app: connect from Windows, macOS, Linux and iOS, and share a Windows, macOS or Linux desktop by turning on its server in settings.
- Hardware video encoding and decoding, with the cursor drawn by the client.
- The server's resolution follows the client's window, restored when the session ends.
- No accounts or relays: connect by IP address and port through the VPN or tunnel you already have.
- Closing the window keeps the app, and its server, running in the tray.
- A Go library to put a server or client session into your own NSGo app.

## Development

With [Go](https://go.dev/dl/) 1.27.3 or later, from the repository root:

```sh
go tool nsgo check              # vet every package
go tool nsgo test               # every package's tests
NSGO_REMOTE_MACOS=1 go test ./internal/host -run MacOS  # on a Mac: type into TextEdit and change the display's mode
set NSGO_REMOTE_WINDOWS=1 && go test ./internal/host -run Windows  # on Windows, in the desktop's session with NSGO_MEDIA_FFMPEG naming NSGo Media's FFmpeg: type into a window, stream the desktop and change the display's mode
NSGO_REMOTE_LINUX=1 go test ./internal/host -run Linux  # on Hyprland: type and click into foot and change the output's mode
cd app && go tool nsgo dev      # run NSGo Remote, a module of its own, whose settings turn on its server; check and test it there too
cd app && go tool nsgo build    # package the app into app/dist
cd app && go tool nsgo build -target ios && go tool nsgo-media bundle -libs DIR dist/*-ios  # an iPhone package with FFmpeg's frameworks, which NSGo Media's go run ./tools/ffmpeg -target ios,ios_simulator builds into DIR
cd app && NSGO_REMOTE_ADDRESS=127.0.0.1:47100 go tool nsgo test -run TestRemote  # wait for the picture of a server turned on in its app's settings, such as one ssh -L 47100:127.0.0.1:47100 pc forwards; with -target ios_simulator, -env passing it and NSGO_MEDIA_FFMPEG naming the unpacked simulator frameworks, TestRemoteInput types into the server and taps it
```

See [ARCHITECTURE.md](ARCHITECTURE.md) for the design and [AGENTS.md](AGENTS.md) for how to work on the project.

## License

Licensed under the [MIT License](LICENSE). The FFmpeg libraries it uses come from NSGo Media under the LGPL 2.1 or later.

Unless you explicitly state otherwise, any contribution you submit is licensed under the MIT License, without any additional terms or conditions.
