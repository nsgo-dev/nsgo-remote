# Requirements

NSGo Remote is a remote desktop for [NSGo](https://github.com/nsgo-dev/nsgo): a Go library, a server program and a client app on it. The server shows its desktop to one client and takes its input over a byte stream the user provides; the server's display follows the client's size while connected.

## Problem

Remote desktops tie their picture to a network stack of their own: accounts, relays, NAT traversal and encryption. Someone who already reaches their machines through SSH, a VPN such as Tailscale or a tunnel such as frp wants only the desktop, as fast as the link allows. Its display should match the window they look at it through, not the monitor on the desk.

## Users

- People controlling their own Windows, macOS and Linux machines from a desktop or an iPhone and iPad, over a channel they set up themselves.
- Developers of NSGo apps embedding a remote session, server or client, through the library.

## Principles

- **Low latency first.** Every queue holds at most what the next frame needs; a slow link drops frames, never delays them.
- **The channel is the user's.** The project speaks over any reliable, ordered byte stream and never dials, relays, authenticates or encrypts.
- **Leave the server as it was.** A display mode changed for a session is restored when it ends, however it ends.

## Final version

| Area | Included |
| --- | --- |
| Library | Server and client sessions on an `io.ReadWriteCloser`, and a client view NSGo apps place |
| Server | Windows, macOS and Linux; a command-line program, then a tray app |
| Client | Windows, macOS, Linux, iOS and iPadOS; Android once NSGo can run it ([roadmap](roadmap.md#m4-complete)) |
| Picture | Hardware H.264, HEVC and AV1 encoding and decoding, software where there is none |
| Cursor | Its shape and position sent apart from the picture and drawn by the client |
| Input | Keyboard by physical key and by text, mouse, wheel, and touch mapped to the mouse |
| Display | The server's resolution and scale follow the client's window or screen, and return to the old mode when the session ends |
| Multiple displays | Choosing a display, or showing all of them |
| Exact sizes | A virtual display matching any client size where the system's modes do not |
| Sound | The server's sound played by the client |
| Clipboard | Text and images both ways |
| Files | Sending files both ways |
| Adapting | Bit rate and frame rate following the measured link |
| Statistics | An overlay of latency, frame rate and bit rate |
| Linux desktops | wlroots compositors (Hyprland, Sway), GNOME and KDE through the desktop portal, and X11 |
| Windows service | Running as a service, so the sign-in screen, UAC prompts and unattended machines work |
| Connections | Desktop clients run a command and talk over its standard input and output, such as `ssh pc nsgo-remote serve --stdio`, or connect to a TCP address; iOS connects to an address |

## Out of scope

- Accounts, discovery, relays, NAT traversal, authentication and encryption: the user's channel provides them.
- More than one client on a server at a time.
- Session recording, chat and remote printing.
- The web and mini programs.

## Constraints

- No cgo and no hand-written C: systems are reached through purego or `syscall`, as NSGo reaches them.
- Video goes through FFmpeg, shared with [NSGo Media](https://github.com/oneo-me/nsgo-media), using only LGPL components loaded as shared libraries.
- Only NSGo's public API, so the project never needs a fork of it.
- Android waits until NSGo can load FFmpeg and draw a stream's frames there without passing them through its pipes.
