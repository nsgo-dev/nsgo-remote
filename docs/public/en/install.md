---
title: Install
description: Build NSGo Remote desktop and iOS packages from source with Go and the NSGo CLI.
group: Using NSGo Remote
order: 2
---

No prebuilt installers are published yet. Build NSGo Remote from source using [Go](https://go.dev/dl/) 1.27.5 or later.

## Build desktop and iOS packages

From the repository root:

```sh
cd app
go tool nsgo build              # macOS, Windows, and Linux packages in app/dist/releases
go tool nsgo build -target ios  # iPhone and iPad package
```

The default `go tool nsgo build` command packages `macos_arm64`, `macos_x64`, `windows_x64`, and `linux_x64` into `app/dist/releases`. The macOS app is unsigned; on a Mac, add `-sign -` to sign it ad hoc or `-sign <identity>` to sign it as yourself.

To run the desktop app directly during development without packaging:

```sh
cd app
go tool nsgo dev
```

## Linux server requirements

To share a Linux desktop, the host machine must run one of these environments:

- **GNOME** or **KDE** (uses the xdg-desktop-portal for capture, cursor, and input)
- **wlroots compositors** such as Hyprland or Sway
- **X11**

## FFmpeg and licensing

NSGo Remote is licensed under the [Apache License 2.0](../../../LICENSE).

The packaged FFmpeg shared libraries come from [NSGo Media](https://github.com/nsgo-dev/nsgo-media) and contain only LGPL components licensed under LGPL 2.1 or later. Each built package includes its full third-party notices in `THIRD_PARTY_NOTICES.txt`.

Continue to [Getting Started](getting-started.md) to configure your first connection.
