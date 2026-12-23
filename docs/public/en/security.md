---
title: Network & Security
description: Understand NSGo Remote's zero-trust transport model, why 127.0.0.1 is the default, and built-in session safety guarantees.
group: Using NSGo Remote
order: 5
---

NSGo Remote intentionally includes no accounts, device discovery, relays, passwords, or encryption. Your VPN, SSH tunnel, or reverse proxy provides authentication and transport encryption; NSGo Remote focuses strictly on the desktop stream.

## Why `127.0.0.1` is the default

By default, the server listens on `127.0.0.1:47100`. Because anyone who can reach the server's TCP port can connect and control the desktop (unless **Read-only** is enabled), binding to loopback prevents accidental exposure on local Wi-Fi or public networks.

Change **IP address** in **Settings** only when you know which interface protects the port. Avoid `0.0.0.0` on untrusted networks.

## Recommended setups

### SSH port forwarding

Keep the server listening on its default `127.0.0.1:47100` on the remote computer, then forward the port from your client machine:

```sh
ssh -L 47100:127.0.0.1:47100 user@remote-host
```

In NSGo Remote, add a connection to `127.0.0.1` on port `47100` and connect. All traffic travels inside the SSH tunnel and no remote firewall port needs to open.

### VPN (Tailscale, WireGuard, or similar)

1. Set the server's **IP address** in **Settings** to the machine's VPN address (for example, its Tailscale `100.x.y.z` or WireGuard IP).
2. Allow TCP port `47100` on the VPN firewall zone.
3. Connect from any device on the same VPN using that VPN IP and port `47100`.

### Tunnel (such as frp)

Keep the server bound to `127.0.0.1:47100` and point your authenticated tunnel client at `127.0.0.1:47100` so the port is never exposed directly to the LAN.

## Built-in safety guarantees

Even though transport security comes from your channel, NSGo Remote enforces strict boundaries inside each session:

- **Server-enforced read-only mode:** When a session is read-only (set by the server, requested by the client, or admitted as an extra viewer), the server drops all keyboard/mouse input, display-resize requests, clipboard writes, and file uploads—never relying on the client to behave.
- **Safe file transfers:** Received filenames are treated as untrusted. Paths attempting directory traversal are rejected, existing files are never overwritten, and partial files from canceled or dropped transfers are removed.
- **Clipboard boundaries:** Clipboard sync pauses on Windows' secure desktop and the macOS login window, and you can restrict clipboard direction per connection.
- **Guaranteed display restoration:** Display modes and virtual displays are written to an on-disk journal before any change, so ending a session—or restarting after a crash—restores the machine's original display state.
- **Scoped macOS Screen Sharing:** The server bridges to the Mac's built-in Screen Sharing only while the Mac's screen is locked.
- **User-session server:** The server runs inside the desktop app under the signed-in user rather than as a privileged background service.
