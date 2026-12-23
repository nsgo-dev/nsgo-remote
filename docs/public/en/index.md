---
title: Introduction
description: Low-latency remote desktop app and Go library built on NSGo and NSGo Media, designed to run over your own VPN or tunnel.
group: Using NSGo Remote
order: 1
---

NSGo Remote is a low-latency remote desktop application and Go library built on [NSGo](https://github.com/nsgo-dev/nsgo) and [NSGo Media](https://github.com/nsgo-dev/nsgo-media). It is made for people who already reach their machines through a VPN, SSH port forward, or tunnel and want only the desktop—as fast as the link allows.

## Supported platforms

| Role | Platforms | Notes |
| --- | --- | --- |
| Server | Windows, macOS, Linux | Built into the desktop app; Linux requires GNOME, KDE, X11, or a wlroots compositor (Hyprland, Sway) |
| Client | Windows, macOS, Linux, iOS, iPadOS | Android is not built yet ([#75](https://github.com/nsgo-dev/nsgo-remote/issues/75)) |

## Core capabilities

- **Display following:** The server's display follows your window size and scale—using a virtual display on macOS and Hyprland for an exact fit—and restores its previous mode when the session ends.
- **Hardware video codecs:** Supports hardware H.264, HEVC, and AV1 (with software fallback when unavailable), adapting bit rate and frame rate to your link.
- **Sound, clipboard, and files:** Plays the server's audio on the client, syncs text, images, and files across clipboards, and transfers files and folders of any size in both directions.
- **Read-only and multi-client sharing:** One client controls the desktop while additional clients watch as read-only viewers; either the server or a connection can enforce read-only mode.
- **Bring your own transport:** No accounts, device discovery, relays, or built-in encryption—connect directly by IP address and port over your VPN or tunnel.
- **Embeddable Go library:** Embed a headless server with `host.Host` or a client view inside an NSGo app with `client.SessionView` over any reliable, ordered `io.ReadWriteCloser`.

## Where to start

1. [Install](install.md) — Build the desktop or iOS app from source.
2. [Getting Started](getting-started.md) — Enable the server, configure permissions and firewall rules, and connect.
3. [Using the App](app.md) — Displays, codecs, sound, clipboard, file transfers, read-only sharing, and iOS controls.
4. [Network & Security](security.md) — Running safely over SSH, WireGuard, Tailscale, or frp.
5. [Go Library](library.md) — Embed NSGo Remote servers and client views in your own Go programs.
