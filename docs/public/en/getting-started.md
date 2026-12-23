---
title: Getting Started
description: Enable remote control on a desktop, configure permissions and firewall access, and connect from another device.
group: Using NSGo Remote
order: 3
---

The same NSGo Remote desktop app acts as both server and client. The server is off by default until you enable it in Settings.

## Quick start

1. On the computer you want to share, open **Settings**.
2. Set **IP address** to the address clients will reach—its VPN IP, `127.0.0.1` for a local tunnel, or `0.0.0.0` for all interfaces—and keep **Port** at `47100` (or pick another).
3. Turn on **Allow remote control of this computer** and grant the permissions your operating system asks for.
4. Allow TCP port `47100` through the computer's firewall if clients connect over a VPN or LAN.
5. On the client device (desktop, iPhone, or iPad), choose **Add connection**, enter a **Name**, **IP address**, and **Port**, save it, and choose **Connect**.

> NSGo Remote asks for no password and does not encrypt traffic. Anyone who can reach the listening port can control the machine unless read-only mode is enabled. See [Network & Security](security.md) before binding to a network interface.

## Choosing a listen address

| Listen address | When to use it |
| --- | --- |
| `127.0.0.1` (default) | Only accepts connections from the same computer—ideal for SSH port forwarding or local tunnels such as frp. |
| Your VPN IP (e.g. Tailscale or WireGuard) | Accepts connections only over your VPN interface. |
| `0.0.0.0` | Listens on every network interface. Use only on a trusted network with firewall rules in place. |

## Operating system permissions

- **macOS:** Turning on **Allow remote control of this computer** prompts for **Screen Recording** and, unless server **Read-only** mode is on, **Accessibility**. NSGo Remote guides you to each toggle in System Settings.
- **Linux (GNOME and KDE):** On the first session, confirm the desktop portal's screen-sharing dialog once. NSGo Remote stores the portal restore token in your user state directory so future sessions connect without prompting again.
- **Windows:** No extra OS permissions are required for standard `SendInput` control. For games or apps that reject synthetic input, see the optional [Windows HID Driver](windows-hid.md).

## System tray and startup

- Closing the desktop app's main window hides the window and keeps the server running in the system tray.
- The tray icon switches to a screen-sharing icon while a client is connected.
- From the tray menu you can open the main window, toggle **Allow remote control of this computer**, view connected clients, choose **Send files…**, cancel active transfers, disconnect a client (or **Disconnect all**), and quit the app.
- Enable **Start at sign-in** in **Settings** to launch NSGo Remote hidden in the tray automatically when you sign in.

Explore every app feature in [Using the App](app.md).
