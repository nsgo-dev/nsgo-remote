# NSGo Remote architecture

NSGo Remote is a Go module on [NSGo](https://github.com/nsgo-dev/nsgo). A server session captures a display, encodes it, sends it with the cursor over a byte stream and injects the input it receives. A client session decodes the picture into an NSGo view and sends the view's input and size back.

The [roadmap](docs/roadmap.md) says what is built and what comes next, and [requirements](docs/requirements.md) what the final version must do. The first version, [M1](docs/roadmap.md#m1-first-version), is built; what this document marks as a goal or gives a later milestone is design.

## Code map

| Package | Responsibility |
| --- | --- |
| `server` | The public server session: `Serve` on a stream, one session at a time, the display restored as it ends |
| `client` | The public client session on a stream, `View` drawing the picture and cursor and taking input, and `SessionView` for connection lifecycle, errors and overlays |
| `host` | The public headless server host: platform backends, display journal, one session at a time with handoff, on TCP or caller-provided streams |
| `internal/wire` | The protocol: the handshake, framing, messages and the send queue's priorities ([protocol](docs/architecture/protocol.md)) |
| `internal/capture` | Frames of the display shown: DXGI Desktop Duplication, ScreenCaptureKit, wlroots screen copy, the portal's PipeWire stream or X11 MIT-SHM as DAMAGE reports changes; all displays composed into one picture |
| `internal/portal` | GNOME and KDE through xdg-desktop-portal: a RemoteDesktop session per server session, its PipeWire stream carrying picture and cursor |
| `internal/dbus`, `internal/pipewire` | A D-Bus client on the wire protocol, and PipeWire's video and sound streams through libpipewire |
| `internal/audio` | The server's sound: WASAPI loopback, ScreenCaptureKit, and PipeWire's monitor of the default output |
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
- Never open a network connection on the user's behalf: the client dials only the address and port the user saved, and the server listens only where its settings say, on `127.0.0.1` unless changed. Neither authenticates nor encrypts. The sole exception is macOS locked-screen capture, which connects to local Screen Sharing only while the session is locked.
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
- Draw the picture in a `gpu.View` from the decoder's NV12 planes, with no view-tree commit per frame, falling back to `core.Image` where NSGo has no GPU or the GPU or decoder cannot; the planes are copied out of hardware decoders until NSGo Media hands frames to `gpu.Device.ImportTexture` ([nsgo-media#104](https://github.com/nsgo-dev/nsgo-media/issues/104)).

## Core flows

**Serve.** Turning the server on in the app's settings restores a journal left behind, then listens on the address and port set there. Embedded callers can hand the host any byte stream; it starts the backends on first use and refuses the stream if they fail. Closing the app window keeps the app and its server running in the tray; quitting ends the session and restores the display.

**Connect.** The client dials a saved connection's address over TCP and hands the connection to a client session. The handshake exchanges versions, the codecs each end supports and the client's view size and scale; the session takes the best of AV1, HEVC and H.264 both have in hardware, else H.264, unless the connection forces one. A server that already has a session refuses the new one.

**Follow.** The client sends its view's size in pixels and its scale whenever they settle. The server journals the shown display's mode and sets the closest one it offers, or, where none fits exactly, adds a virtual display of the view's size in its stead on macOS and Hyprland; the picture's units carry its new size, and the client fits the picture to its view.

**Displays.** A server with several displays lists them to the client, which shows the primary first and can switch to another or to all of them in one picture mid-session. Only a single display shown follows the view ([display](docs/architecture/display.md#choosing-a-display)).

**Stream.** Capture delivers the newest frame when the screen changes; the encoder turns it into an access unit tuned for latency, with no B-frames. A frame the send queue cannot take yet is replaced by the next one, and the client asks for a keyframe when decoding fails or frames dropped. As the link slows, the server lowers the bit rate, then the frame rate, and raises them back once it clears, so a slow link gets a softer or slower picture rather than a late one.

**Input.** The client view turns keys into physical key codes and typed text, touches into mouse actions, and the mouse into positions or, while a game hides the server's cursor, motion. The server injects them into its session in order.

**Sound.** The server sends what its system plays as Opus stamped with the session clock, or no sound where it cannot capture it. The client delays it to the picture's latency or the packets' jitter, whichever is longer, and plays slightly faster or slower to follow drift between the clocks rather than skipping.

**Clipboard and files.** While both ends take it, each copy on one end reaches the other's clipboard, files included up to 256 MB; each saved connection keeps it both ways, one way or off. Files and folders of any size go both ways: dropped on or picked in the client to the server user's desktop, and sent by the server into the client user's downloads, unless the host or client names another folder ([protocol](docs/architecture/protocol.md#clipboard-and-files)).

**End.** Closing either end, a broken stream or a missed heartbeat ends the session; the server releases the keys and buttons the client held, then removes the virtual display, restores every mode in the journal and clears it.

## Data and state

The server keeps only the display journal, of modes and virtual displays, and, on GNOME and KDE, the portal's restore token, in the user's state directory; a killed server spends the token, so the portal asks again. Each end keeps clipboard files from the other in a temporary folder of the session. The app stores its saved connections and its settings, the server's among them, in NSGo's storage. The protocol carries no state between sessions.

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
