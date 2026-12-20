# Requirements

NSGo Remote is a remote desktop for [NSGo](https://github.com/nsgo-dev/nsgo): a Go library and one app on it. Every desktop build of the app is a client and carries the server, which a setting turns on; the server shows its desktop to one or more clients, with at most one controlling it, over a TCP connection the user's channel carries. Its display follows a controlling client's size while connected.

## Problem

Remote desktops tie their picture to a network stack of their own: accounts, relays, NAT traversal and encryption. Someone who already reaches their machines through SSH, a VPN such as Tailscale or a tunnel such as frp wants only the desktop, as fast as the link allows. Its display should match the window they look at it through, not the monitor on the desk.

## Users

- People controlling or viewing Windows, macOS and Linux machines from a desktop or an iPhone and iPad, over a channel they set up themselves.
- Developers of NSGo apps embedding a remote session, server or client, through the library.

## Principles

- **Low latency first.** Every queue holds at most what the next frame needs; a slow link drops frames, never delays them.
- **The channel is the user's.** The app connects to the IP address and port the user enters, and never discovers, relays, authenticates or encrypts; the library speaks over any reliable, ordered byte stream.
- **Leave the server as it was.** A display mode changed for a session is restored when it ends, however it ends.

## Final version

| Area | Included |
| --- | --- |
| Library | Server and client sessions on an `io.ReadWriteCloser`, and a client view NSGo apps place |
| Server | Built into the desktop app on Windows, macOS and Linux, turned on in its settings, listening on the address and port set there |
| Tray | Closing the window keeps the app and its server running in the tray; the app can start at sign-in |
| Client | Windows, macOS, Linux, iOS and iPadOS; Android once NSGo can run it ([#75](https://github.com/oneo-me/nsgo-remote/issues/75)) |
| Picture | Hardware H.264, HEVC and AV1 encoding and decoding, software where there is none |
| Cursor | Its shape and position sent apart from the picture and drawn by the client |
| Input | Keyboard by physical key and by text, mouse, wheel, and touch mapped to the mouse |
| Display | The server's resolution and scale follow the controlling client's window or screen, and return to the old mode when it ends |
| Read-only | Server-enforced or client-side view-only sessions with no input, display changes, clipboard writes or file uploads |
| Multi-client | Multiple concurrent clients sharing one server's capture, with at most one controlling session at a time |
| Multiple displays | Choosing a display, or showing all of them |
| Exact sizes | A virtual display matching any client size where the system's modes do not |
| Sound | The server's sound played by the client |
| Clipboard | Text, images and files both ways |
| Files | Files and folders of any size both ways: dropped on or picked in the client, or sent from the server, with progress and cancel; files either way through the clipboard |
| Adapting | Bit rate and frame rate following the measured link |
| Statistics | An overlay of latency, frame rate and bit rate |
| Linux desktops | wlroots compositors (Hyprland, Sway), GNOME and KDE through the desktop portal, and X11 |
| Connections | Saved by name, IP address and port, on every client |

## Out of scope

- Accounts, discovery, relays, NAT traversal, authentication and encryption: the user's channel provides them.
- A server program or system service of its own: no sign-in screen, UAC secure desktop or machine with nobody signed in.
- Connecting through commands such as `ssh`; the user's channel forwards or exposes the port instead.
- Session recording, chat and remote printing.
- The web and mini programs.

## Constraints

- No cgo and no hand-written C: systems are reached through purego or `syscall`, as NSGo reaches them.
- Video goes through FFmpeg, shared with [NSGo Media](https://github.com/nsgo-dev/nsgo-media), using only LGPL components loaded as shared libraries.
- Only NSGo's public API, so the project never needs a fork of it.
- Android waits until NSGo can load FFmpeg and draw a stream's frames there without passing them through its pipes.
