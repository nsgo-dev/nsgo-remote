# Requirements

What NSGo Remote is for, what its final version holds and what it leaves out. Everything here is built except where a row says otherwise; [GitHub Issues](https://github.com/nsgo-dev/nsgo-remote/issues) track what is left.

## Problem

Remote desktops tie their picture to a network stack of their own: accounts, relays, NAT traversal and encryption. Someone who already reaches their machines through SSH, a VPN such as Tailscale or a tunnel such as frp wants only the desktop, as fast as the link allows. Its display should match the window they look at it through, not the monitor on the desk.

## Users

- People controlling or viewing their Windows, macOS and Linux machines from a desktop, an iPhone or an iPad.
- Developers embedding a server or client session in an NSGo app.

## Principles

- **Low latency first.** A slow link drops frames, never delays them.
- **The channel is the user's.** The app connects to the address the user enters, and the library speaks over the stream it is given.
- **Leave the server as it was.** A display changed for a session is restored when it ends, however it ends.

## Final version

| Area | Included |
| --- | --- |
| Library | Server and client sessions on an `io.ReadWriteCloser`, and a client view NSGo apps place |
| Server | Built into the desktop app on Windows, macOS and Linux, off until a setting turns it on |
| Linux desktops | wlroots compositors (Hyprland, Sway), GNOME and KDE through the desktop portal, and X11 |
| Client | Windows, macOS, Linux, iOS and iPadOS; Android is not built yet ([#75](https://github.com/nsgo-dev/nsgo-remote/issues/75)) |
| Connections | Saved by name, IP address and port |
| Sharing | One controlling client, and read-only viewers beside it when the server allows several |
| Read-only | Set by the server or the client: no input, display changes, clipboard writes or uploads |
| Picture | Hardware H.264, HEVC and AV1, software where there is none, with a rate that follows the link |
| Display | Size and scale follow the controlling client's view, exactly where a virtual display can match it |
| Multiple displays | One of them, or all in one picture |
| Input | Keys by position and text by character, mouse, wheel, and touch mapped to the mouse |
| Privacy screen | Covers the server's own displays while the controlling client asks for it; macOS only so far |
| Locked screens | Unlocking a Mac from the client; Windows' secure desktop only for an embedding host with the rights to it |
| Sound | The server's, played by the client |
| Clipboard | Text, images and files, both ways or one |
| Files | Files and folders of any size, both ways, with progress and cancel |
| Statistics | An overlay of latency, frame rate and bit rate |
| Tray | Keeps the app and its server running with the window closed, and starts them at sign-in |

## Out of scope

- Accounts, discovery, relays, NAT traversal, authentication and encryption, which the user's channel provides.
- Connecting through commands such as `ssh`; the channel forwards or exposes the port instead.
- A server program or system service apart from the app. The app therefore reaches neither Windows' secure desktop nor a machine with nobody signed in.
- Session recording, chat and remote printing.
- The web and mini programs.

## Constraints

- FFmpeg comes from [NSGo Media](https://github.com/nsgo-dev/nsgo-media), with only LGPL components loaded as shared libraries.
- Android waits until NSGo can load FFmpeg there and draw a stream's frames without passing them through its pipes.
- How the code reaches systems and NSGo is an architecture [boundary](../ARCHITECTURE.md#boundaries).
