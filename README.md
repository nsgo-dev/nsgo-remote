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
  <a href="https://nsgo.dev/remote/"><img alt="Website" src="https://img.shields.io/badge/Website-nsgo.dev%2Fremote-0969da"></a>
  <a href="https://nsgo.dev/remote/docs/"><img alt="Docs" src="https://img.shields.io/badge/docs-nsgo.dev%2Fremote-0969da"></a>
  <a href="https://nsgo.dev/sponsors/"><img alt="Sponsors" src="https://img.shields.io/badge/Sponsors-nsgo.dev-ea4aaa?logo=githubsponsors&logoColor=white"></a>
</p>

<p align="center">
  A low-latency remote desktop for people who already reach their machines through a VPN or tunnel. It is an app and a Go library, built on <a href="https://github.com/nsgo-dev/nsgo">NSGo</a>.
</p>

## Features

- Connect from Windows, macOS, Linux and iOS, and share a Windows, macOS or Linux desktop from the same app.
- The server's display follows the size of your window and returns to its old mode when you leave.
- Hardware H.264, HEVC and AV1, with a bit rate and frame rate that follow the link.
- The server's sound plays on the client, and the clipboard and files go both ways.
- One client controls while others watch, and a server or a connection can be read-only.
- No accounts, discovery or relays: connect by IP address and port.

## Install

No packages are published yet. Build them with [Go](https://go.dev/dl/) 1.27.5 or later, from the repository root:

```sh
cd app
go tool nsgo build              # macOS, Windows and Linux packages, in app/dist/releases
go tool nsgo build -target ios  # an iPhone and iPad package
```

A Linux server needs GNOME, KDE, X11 or a wlroots compositor such as Hyprland.

## Getting started

1. On the computer to share, open Settings and set **IP address** to its VPN address, or `0.0.0.0` for every network. The default, `127.0.0.1`, takes only connections from the computer itself, such as a tunnel's.
2. Turn on **Allow remote control of this computer** and grant the permissions the system asks for.
3. Let port 47100 through the computer's firewall.
4. On the other device, choose **Add connection**, enter the server's IP address and port, and connect.

The server asks for no password and encrypts nothing: anyone who can reach its port can use it. Listen only where your VPN or tunnel protects the connection.

Files dropped on a session arrive on the server's desktop. Closing the app's window keeps the server running in the tray, whose menu sends files back, disconnects clients and quits.

## Library

`host.Host` serves this computer, and `client.SessionView` shows a server in an NSGo view:

```go
h := &host.Host{}
err := h.Start(host.DefaultAddress) // or h.Serve(ctx, stream, "peer")

view := client.SessionView{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", "10.0.0.2:47100")
}}
```

Both run over any reliable, ordered `io.ReadWriteCloser`, not only TCP. For a host or view of your own, use the sessions underneath: `server.Server` and `client.Connect`.

## Development

From the repository root:

```sh
go tool nsgo check  # vet every package
go tool nsgo test   # run the headless tests
```

The app is a module of its own, with its own checks and tests. From `app`:

```sh
go tool nsgo check
go tool nsgo test
go tool nsgo dev    # run the app
```

Changes to a platform backend also need the [tests on a real desktop](ARCHITECTURE.md#verification).

Read [ARCHITECTURE.md](ARCHITECTURE.md) for the design, [requirements](docs/requirements.md) for the scope and [AGENTS.md](AGENTS.md) for how to work on the project. Bugs, proposals and planned work live in [GitHub Issues](https://github.com/nsgo-dev/nsgo-remote/issues).

## License

Licensed under the [Apache License, Version 2.0](LICENSE). The FFmpeg libraries in the packages come from [NSGo Media](https://github.com/nsgo-dev/nsgo-media) under the LGPL 2.1 or later; each package lists its licenses in `THIRD_PARTY_NOTICES.txt`.

Unless you explicitly state otherwise, any contribution intentionally submitted for inclusion in the project by you, as defined in the Apache-2.0 license, shall be licensed under Apache-2.0, without any additional terms or conditions.
