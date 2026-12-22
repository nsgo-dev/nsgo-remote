# NSGo Remote architecture

NSGo Remote is a Go module on [NSGo](https://github.com/nsgo-dev/nsgo). A server session captures a display, encodes it, sends it with the cursor over a byte stream and injects the input it receives. A client session decodes the picture into an NSGo view and sends the view's input and size back.

The [requirements](docs/requirements.md) say what the final version must do, and [GitHub Issues](https://github.com/oneo-me/nsgo-remote/issues) track what is left. What this document marks as a goal is design, not built.

## Code map

| Package | Responsibility |
| --- | --- |
| `server` | Public server: stream sessions, read-only enforcement, shared capture/cursor/sound fan-out and display restore |
| `client` | Public client session, read-only mode, `View` for picture/cursor/input and `SessionView` for lifecycle and overlays |
| `host` | Public headless server host: platform backends, display journal, single-session handoff or concurrent viewers, on TCP or caller streams |
| `internal/wire` | The protocol: the handshake, framing, messages and the send queue's priorities ([protocol](docs/architecture/protocol.md)) |
| `internal/capture` | Frames of the display shown on each system, or of all displays composed into one picture |
| `internal/portal` | GNOME and KDE through xdg-desktop-portal: a RemoteDesktop session per server session, its PipeWire stream carrying picture and cursor, and its clipboard where the compositor offers no data control |
| `internal/dbus`, `internal/pipewire` | A D-Bus client on the wire protocol, and PipeWire's video and sound streams through libpipewire |
| `internal/audio` | The server's sound on each system |
| `internal/encode` | Low-latency video encoders backed by NSGo Media's codec package, offering AV1 and HEVC where hardware encodes them, then H.264 |
| `internal/adapt` | Following the link with the bit rate and frame rate |
| `internal/inject` | Input into the server's session on each system, on Windows through NSGo Remote's HID driver or `SendInput`, typing text through spare key codes |
| `internal/display` | Listing displays and their places, the one shown and how its pixels map onto the desktop, display modes, virtual displays, and the journal that restores them ([display](docs/architecture/display.md)) |
| `internal/cursor` | The cursor's shape and position on each system |
| `internal/macos` | The macOS calls the backends share, through purego |
| `internal/transfer` | File transfers and keeping the two clipboards in step, for both sessions |
| `internal/folders` | The user's desktop and downloads folders, wherever each system keeps them |
| `internal/clipboard` | The server's clipboard on each system: on wlroots through data control, which needs no window, and on X11 through a window of its own |
| `internal/rfb` | Screen Sharing on macOS's locked screen, through an RFB loopback client and bridge |
| `internal/windows` | The Win32 calls the Windows backends share, through `syscall`, in a process aware of each monitor's DPI |
| `internal/wayland` | A Wayland client on the wire protocol for the wlroots backends |
| `internal/x11` | An X11 client on the wire protocol for the X11 backends, used in an X11 session or where no Wayland backend runs, never on Xwayland |
| `drivers/winhid` | The optional Windows HID driver, built apart with the WDK, and the pure-Go package that installs it ([Windows HID driver](docs/architecture/winhid.md)) |
| `app` | NSGo Remote, a Go module of its own: saved connections and the session window, the server behind a setting on desktops, and the tray that keeps it running with the window closed |

NSGo Media's codec package owns the FFmpeg binding, the libraries' builds and their packaging.

## Boundaries

- Import only NSGo's and NSGo Media's public packages, so the module works with their releases and never forks them.
- Never use cgo or write C; reach systems through purego or `syscall`. The one exception is the Windows HID driver's source under `drivers/winhid/driver`, which no Go package builds.
- Never open a network connection on the user's behalf: the client dials only the address the user saved, and the server listens only where its settings say, `127.0.0.1` unless changed. Neither authenticates nor encrypts.
- Connect to local Screen Sharing only for macOS locked-screen capture, and only while the session is locked.
- Keep one desktop app: the server is code in the app, never a program or system service of its own, so it always runs in the signed-in user's desktop session.
- Keep every queue bounded by frames, not time: capture keeps the newest frame, the encoder takes one at a time, and the send queue holds at most one picture frame behind input and control.
- Send input, cursor and control, then sound, before picture data, and clipboard and file data after it, so a large frame or transfer never delays a click.
- Write received files only below the folder their kind names, never replacing what is there, and remove a transfer's files when it is canceled or its session ends.
- Leave the clipboard alone while the screen is locked: on the Windows secure desktop and at the macOS login window.
- Through the Windows HID driver, never call `SendInput` or `SetCursorPos`: text is pasted or typed by keys instead.
- Write a display's old mode to the journal before changing it, and a virtual display before adding it, so a crash, a lost stream or a killed process still restores the displays.
- Keep `host` and `server` free of NSGo UI imports, so headless binaries can embed the server without UI or cgo dependencies.
- Leave the client app's look to `app`: the client's views draw only the picture and cursor, with the caller's labels and overlays.
- The reactive graph belongs to NSGo's engine goroutine; session workers reach it only through `Scope.Post` and never block on it.
- Draw the picture in a `gpu.View` from the decoder's NV12 planes, with no view-tree commit per frame, and fall back to `core.Image` where the GPU or decoder cannot.
- Copy the planes out of hardware decoders until NSGo Media hands frames to `gpu.Device.ImportTexture` ([nsgo-media#104](https://github.com/nsgo-dev/nsgo-media/issues/104)).

## Core flows

**Serve.** Turning the server on in the app's settings restores a journal left behind, then listens on the address and port set there. Embedded callers can hand the host any byte stream; it starts the backends on first use and refuses the stream if they fail. Closing the app window keeps the app and its server running in the tray; quitting ends the session and restores the display.

**Connect.** The client dials a saved address over TCP and hands the stream to a session. Handshake exchanges versions, codecs, capabilities (including read-only) and view size; the session picks the best hardware codec both offer among AV1, HEVC and H.264, else H.264, unless forced. At most one controlling session runs at once; read-only viewers join concurrently when allowed, and a full server refuses new ones.

**Follow.** A controlling client sends its view's pixel size and scale once settled. The server journals the shown display's mode and sets the closest match, or adds a virtual display of that size on macOS and Hyprland; picture units carry the new size, and the client fits them to its view. Read-only sessions never alter the display.

**Displays.** A multi-display server lists its displays to clients, primary first; a sole session, the controlling session or the host can switch to one display or all composed together, while multiple read-only viewers share the active choice. Only a single display shown to a controlling session follows the view ([display](docs/architecture/display.md#choosing-a-display)).

**Stream.** Shared capture runs while any session is attached, delivering the newest frame on screen changes; per-codec encoders emit low-latency units without B-frames, sending keyframes on join or drop. Unsent frames in a session's queue are replaced by newer ones without blocking capture or other sessions. On slow links the server lowers bit rate then frame rate and raises them back once clear.

**Input.** The client maps keys to physical key codes and typed text, touches to mouse actions, and the mouse to positions or, while a game hides the cursor, raw motion; the server injects them in order. Read-only sessions suppress input on the client and never inject on the server.

**Sound.** While any session wants sound, shared capture encodes system audio as Opus and fans it out stamped with each session's clock. The client delays playback to match picture latency or jitter and adjusts playback rate to follow clock drift rather than skipping.

**Clipboard and files.** When enabled on both ends, copies sync text, images and files up to 256 MB (two-way, one-way or off per connection). Files and folders of any size transfer both ways—dropped or picked in the client to the server's desktop, and sent from the server to the client's downloads ([protocol](docs/architecture/protocol.md#clipboard-and-files)). Read-only sessions refuse client-to-server clipboard writes and file uploads.

**End.** Closing either end, a broken stream or missed heartbeats end a session. When a controlling session ends, the server releases held input, removes any virtual display and restores the display journal; disconnecting a read-only viewer leaves an active controlling session untouched.

## Data and state

The server keeps only the display journal, of modes and virtual displays, and, on GNOME and KDE, the portal's restore token, in the user's state directory; a killed server spends the token, and one that restores no monitor is dropped, so the portal asks again. Each end keeps clipboard files from the other in a temporary folder of the session. The app stores its saved connections and its settings, the server's among them, in NSGo's storage. The protocol carries no state between sessions.

## Verification

`internal/wire`, the sessions and the host have headless tests over in-memory pipes with fake capture, injection and displays, virtual ones included, and the X11 backends over a fake X server; so do choosing modes, mapping pixels across displays, composing them and the HID usages.

Latency is measured by `client`'s `TestLatency` and drawing's cost by `TestDrawCost`, with their results in [performance](docs/architecture/performance.md).

The picture's shader is tested headless on NSGo's software device and in its view, and its colors on Metal with `nsgo test -target macos`.

Capture, sound, injection and display modes are tested on real machines:

| Machine | Reached through | Enabled by |
| --- | --- | --- |
| macOS | this Mac, into TextEdit; a virtual display it mirrors | `NSGO_REMOTE_MACOS` |
| Windows 11 | `ssh pc`, from the desktop's session; elevated, through the HID driver once installed | `NSGO_REMOTE_WINDOWS` |
| Linux on Omarchy's Hyprland | `ssh linux`, into foot terminals; headless outputs beside its own | `NSGO_REMOTE_LINUX` |
| Linux on X11 | Ubuntu's Xorg with the dummy driver, with and without openbox, and Xvfb, into windows the tests map | `NSGO_REMOTE_X11` |
| Linux on Ubuntu's GNOME | its session, into foot, once the portal's dialog is confirmed | `NSGO_REMOTE_PORTAL` |

## Subjects

| Document | Read before changing |
| --- | --- |
| [Protocol](docs/architecture/protocol.md) | Messages, the handshake, framing or the send queue |
| [Display](docs/architecture/display.md) | Showing displays, following the client's size, display modes, virtual displays or restoring them |
| [Performance](docs/architecture/performance.md) | Capture, encoding, the send queue or drawing the picture |
| [Windows HID driver](docs/architecture/winhid.md) | The driver, its reports, typing text through it, or installing and signing it |
