---
title: Development & Testing
description: Run checks, headless tests, real-desktop verification tests, and latency or drawing benchmarks for NSGo Remote.
group: Go library
order: 3
---

NSGo Remote uses [Go](https://go.dev/dl/) 1.27.5 or later and the NSGo CLI via `go tool nsgo`. The desktop/mobile app under `app/` is its own Go module.

## Checks and headless tests

From the repository root:

```sh
go tool nsgo check  # vet every package
go tool nsgo test   # run headless unit and integration tests
```

From `app/`:

```sh
go tool nsgo check
go tool nsgo test
go tool nsgo dev    # run the app in development mode
```

Headless tests cover the wire protocol, sessions, `host.Host` over in-memory streams with fake displays, X11/portal/D-Bus clients against fake servers, and the picture shader on NSGo's software renderer (or Metal with `-target macos`).

## FFmpeg for tests (`NSGO_MEDIA_FFMPEG`)

Where the system does not provide a loadable FFmpeg build, set `NSGO_MEDIA_FFMPEG` to the directory containing [NSGo Media's FFmpeg](https://nsgo.dev/media/docs/core/ffmpeg/) shared libraries before running tests.

## Real-desktop tests

Platform backends require testing on a real desktop. These tests type into windows, change display modes, stream the screen, and use the clipboard—leave the machine untouched while they run:

| Desktop | Command |
| --- | --- |
| macOS | `NSGO_REMOTE_MACOS=1 go test -p 1 ./host ./internal/... -run Mac` |
| Windows 11 (desktop session) | `set NSGO_REMOTE_WINDOWS=1&& go test -p 1 ./host ./client ./internal/... -run Windows` |
| Hyprland (`foot` installed) | `NSGO_REMOTE_LINUX=1 go test -p 1 ./host ./client ./internal/... -run Linux` |
| X11 (`DISPLAY` set) | `NSGO_REMOTE_X11=1 go test -p 1 ./host ./internal/... -run X11` |
| GNOME or KDE (`foot` installed) | `NSGO_REMOTE_PORTAL=1 go test -p 1 ./host -run Portal` |

- **GNOME / KDE:** Confirm the portal permission dialog once.
- **X11:** Run against a real Xorg server or the Xorg dummy driver (Xvfb cannot change display modes).
- **Windows:** Run elevated to exercise the optional [Windows HID Driver](windows-hid.md).

To test the app end to end against a running server, set `NSGO_REMOTE_ADDRESS` to the server's `host:port` and run from `app/`:

```sh
NSGO_REMOTE_ADDRESS=10.0.0.2:47100 go tool nsgo test -run TestRemote
```

With `-target ios_simulator`, pass `NSGO_REMOTE_ADDRESS` and `NSGO_MEDIA_FFMPEG` (pointing to the unpacked simulator frameworks) through `-env`.

## Latency and drawing benchmarks

### End-to-end latency (`TestLatency`)

Measures from frame capture on the server to a decoded frame ready to draw on the client (keep something moving on the server screen so frames are sent):

```sh
NSGO_REMOTE_LATENCY=10.0.0.2:47100 go test ./client -run TestLatency -v
```

### Client drawing cost (`TestDrawCost`)

Measures client rendering alone (`gpu.View` vs `core.Image`) using a pre-encoded loop served by `TestDrawServe`:

```sh
NSGO_REMOTE_DRAW_SERVE=127.0.0.1:47188 go test ./client -run TestDrawServe -timeout 0
go tool nsgo test -target macos -run TestDrawCost -env NSGO_REMOTE_DRAW=127.0.0.1:47188 -env NSGO_REMOTE_DRAW_TIME=30s ./client
```

Pass `NSGO_MEDIA_FFMPEG` via `-env` if the system has no loadable FFmpeg.

## Further reading

- [Architecture overview](../../../ARCHITECTURE.md)
- [Requirements and scope](../../../docs/requirements.md)
- [Performance measurements](../../../docs/architecture/performance.md)
- [Contributor guidelines](../../../AGENTS.md)
