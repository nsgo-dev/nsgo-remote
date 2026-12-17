# NSGo Remote architecture

NSGo Remote is a Go module on [NSGo](https://github.com/nsgo-dev/nsgo). A server session captures a display, encodes it, sends it with the cursor over a byte stream and injects the input it receives. A client session decodes the picture into an NSGo view and sends the view's input and size back.

The [roadmap](docs/roadmap.md) says what is built and what comes next, and [requirements](docs/requirements.md) what the final version must do. The first version, [M1](docs/roadmap.md#m1-first-version), is built; what this document marks as a goal or gives a later milestone is design.

## Code map

| Package | Responsibility |
| --- | --- |
| `server` | The public server session: `Serve` on a stream, one session at a time, the display restored as it ends |
| `client` | The public client session on a stream, `View` for drawing the picture, on the GPU where NSGo has one, and the cursor and taking input, and `SessionView` for connection lifecycle, errors and overlays |
| `host` | The public headless server host: platform backends, display journal, one session at a time with handoff, on TCP or caller-provided streams |
| `internal/wire` | The protocol: the handshake, framing, messages and the send queue's priorities ([protocol](docs/architecture/protocol.md)) |
| `internal/capture` | Frames of the display shown, one backend per system: DXGI Desktop Duplication, ScreenCaptureKit, wlroots ext-image-copy-capture or else wlr-screencopy, the desktop portal's PipeWire stream, and X11 MIT-SHM or else GetImage as DAMAGE reports changes; all displays composed into one picture |
| `internal/portal` | GNOME and KDE through xdg-desktop-portal: a RemoteDesktop session per server session, its PipeWire stream carrying picture and cursor; input calls wait for replies, as the portal reorders pending ones |
| `internal/dbus`, `internal/pipewire` | A D-Bus client on the wire protocol, and PipeWire's video and sound streams through libpipewire |
| `internal/audio` | The server's sound: WASAPI loopback, ScreenCaptureKit, and PipeWire's monitor of the default output |
| `internal/encode` | Low-latency video encoders backed by NSGo Media's codec package, offering AV1 and HEVC where hardware encodes them, then H.264 |
| `internal/adapt` | Following the link with the bit rate and frame rate |
| `internal/inject` | Input into the server's session: NSGo Remote's HID driver or `SendInput`, `CGEvent`, wlroots virtual pointer and keyboard, the desktop portal, and XTEST, typing text through spare key codes |
| `internal/display` | Listing displays and their places, the one shown and how its pixels map onto the desktop, setting display modes, and the journal that restores them ([display](docs/architecture/display.md)) |
| `internal/cursor` | The cursor's shape and position on each system; on wlroots, Hyprland's own cursors, whose images it leaves clear, are found by comparing the screen with and without the cursor |
| `internal/macos` | The macOS calls the backends share, through purego |
| `internal/transfer` | File transfers and keeping the two clipboards in step, for both sessions |
| `internal/folders` | The user's desktop and downloads folders, wherever each system keeps them |
| `internal/clipboard` | The server's clipboard: the Win32 clipboard, macOS's pasteboard, on wlroots the data control protocol, which needs no window, and on X11 the CLIPBOARD selection through a window of its own |
| `internal/rfb` | Screen Sharing on macOS's locked screen, through an RFB loopback client and bridge |
| `internal/windows` | The Win32 calls the Windows backends share, through `syscall`, in a process aware of each monitor's DPI |
| `internal/wayland` | A Wayland client on the wire protocol, which the wlroots backends share |
| `internal/x11` | An X11 client on the wire protocol, which the X11 backends share; the server uses them in an X11 session, or where no Wayland backend runs, but never on Xwayland, whose screen holds only X clients' windows |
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
- Write a display's old mode to the journal before changing it, so a crash, a lost stream or a killed process still restores it.
- Keep `host` and `server` free of NSGo UI imports, so headless binaries can embed the server without UI or cgo dependencies.
- Leave the client app's look to `app`: the client's views draw only the picture and cursor, with the caller's labels and overlays.
- The reactive graph belongs to NSGo's engine goroutine; session workers reach it only through `Scope.Post` and never block on it.
- Draw the picture in a `gpu.View` from the decoder's NV12 planes, converting them in its shader, with no view-tree commit per frame; fall back to `core.Image`'s RGBA pixel buffers where NSGo has no GPU, or when the GPU or the decoder cannot. The planes are copied out of the hardware decoder until NSGo Media hands its frames to `gpu.Device.ImportTexture` ([nsgo-media#104](https://github.com/nsgo-dev/nsgo-media/issues/104)).

## Core flows

**Serve.** Turning the server on in the app's settings restores a journal left behind, then listens on the address and port set there. Embedded callers can hand the host any byte stream; it starts the backends on first use and refuses the stream if they fail. Closing the app window keeps the app and its server running in the tray; quitting ends the session and restores the display.

**Connect.** The client dials a saved connection's address over TCP and hands the connection to a client session. The handshake exchanges versions, the codecs each end supports and the client's view size and scale. The server offers AV1, HEVC and H.264 in that order and the client the ones its hardware decodes, so the session takes the best both have in hardware, else H.264; a connection may force one codec, and the session fails saying which end lacks it. A server that already has a session refuses the new one.

**Follow.** The client sends its view's size in pixels and its scale whenever they settle. The server journals the shown display's mode and sets the closest one it offers; the picture's units carry its new size, and the client fits the picture to its view.

**Displays.** A server with several displays lists them to the client, which shows the primary first and can switch to another or to all of them in one picture mid-session. Switching restores the display left, and only a single display shown follows the view ([display](docs/architecture/display.md#choosing-a-display)).

**Stream.** Capture delivers the newest frame when the screen changes; the encoder turns it into an access unit tuned for latency, with no B-frames. A frame the send queue cannot take yet is replaced by the next one. When the client's decoder fails or frames were dropped, it asks for a keyframe. When frames drop, pictures wait or the round trip rises, the server lowers the bit rate, then the frame rate, and raises them back once the link clears, so a slow link gets a softer or slower picture rather than a late one.

**Input.** The client view turns keys into physical key codes and typed text, touches into mouse actions, and the mouse into positions or, while a game hides the server's cursor, motion. The server injects them into its session in order.

**Sound.** The server sends what its system plays as Opus stamped with the session clock, or no sound where it cannot capture it. The client delays it to the picture's latency or the packets' jitter, whichever is longer, and plays slightly faster or slower to follow drift between the clocks rather than skipping.

**Clipboard and files.** While both ends take it, each copy on one end reaches the other's clipboard, files included up to 256 MB; each saved connection keeps it both ways, one way or off. Files and folders of any size go both ways: dropped on or picked in the client to the server user's desktop, and sent by the server into the client user's downloads, unless the host or client names another folder ([protocol](docs/architecture/protocol.md#clipboard-and-files)).

**End.** Closing either end, a broken stream or a missed heartbeat ends the session; the server releases the keys and buttons the client held, so none stays down for the user at the machine, then restores every mode in the journal and clears it.

## Data and state

The server keeps only the display journal and, on GNOME and KDE, the portal's restore token, in the user's state directory; a killed server spends the token, so the portal asks again. Each end keeps clipboard files from the other in a temporary folder of the session. The app stores its saved connections and its settings, the server's among them, in NSGo's storage. The protocol carries no state between sessions.

## Verification

`internal/wire` and the sessions have headless tests over in-memory pipes with fake capture, injection and displays, and the X11 backends over a fake X server. Choosing modes, mapping pixels across displays, composing all of them and the HID usages are shared by the backends and tested headless.

End-to-end latency is measured by `client`'s `TestLatency`, from each picture's capture to its decoded copy ready to draw, on the server's clock as the heartbeats estimate it; drawing then waits at most one refresh. For the first version, installed packages served from the tray over the local network, for 30 seconds of a terminal printing every 10 ms:

| Server | Client | Encoder | Picture | Rate | Median | 95th percentile |
| --- | --- | --- | --- | --- | --- | --- |
| macOS on an M1 Max | Windows 11 | `h264_videotoolbox` | 1920×1080 | 57 fps | 11.8 ms | 18.5 ms |
| Windows 11 in a QEMU VM without a GPU | the Mac | `h264_mf` | 1280×800 | 20 fps | 31.7 ms | 50.3 ms |
| Omarchy's Hyprland in a QEMU VM without VAAPI | the Mac | `libopenh264` | 1920×1080 | 56 fps | 27.3 ms | 39.5 ms |

On the M1 Max, VideoToolbox's HEVC matched H.264's picture at about half the bit rate: for 1920×1080 of scrolling text beside a moving gradient, 38.6 dB of luma PSNR at 2.7 Mbps against H.264's 39.0 dB at 6.0 Mbps.

`client`'s `TestDrawCost` weighs drawing alone: a `TestDrawServe` process sends a looped H.264 stream at 60 fps, each picture stamped as it is sent, and the client draws it in a macOS target window of 2560×1440 pixels, on the GPU and then through `core.Image`, reporting its process's CPU and each picture's time from sending to being handed to the platform. On the M1 Max, for 30 seconds each:

| Picture | Drawn through | Drawn | Client CPU | Median | 95th percentile |
| --- | --- | --- | --- | --- | --- |
| 3840×2160 | `gpu.View` | 59.8 fps | 31% of a core | 11.4 ms | 12.4 ms |
| 3840×2160 | `core.Image` | 25.8 fps | 163% | 15.5 ms | 130.9 ms |
| 1920×1080 | `gpu.View` | 57.3 fps | 21% | 6.6 ms | 7.6 ms |
| 1920×1080 | `core.Image` | 60.0 fps | 72% | 16.2 ms | 16.8 ms |

The picture's shader is tested headless on NSGo's software device and in its view, and its colors on Metal with `nsgo test -target macos`.

Capture, sound, injection and display modes are tested on real machines:

| Machine | Reached through | Enabled by |
| --- | --- | --- |
| macOS | this Mac, into TextEdit | `NSGO_REMOTE_MACOS` |
| Windows 11 | `ssh pc`, from the desktop's session; elevated, through the HID driver once installed | `NSGO_REMOTE_WINDOWS` |
| Linux on Omarchy's Hyprland | `ssh linux`, into foot terminals; a headless output added beside its own for several displays | `NSGO_REMOTE_LINUX` |
| Linux on X11 | Ubuntu's Xorg with the dummy driver, with and without openbox, and Xvfb, into windows the tests map | `NSGO_REMOTE_X11` |
| Linux on Ubuntu's GNOME | its session, into foot, once the portal's dialog is confirmed | `NSGO_REMOTE_PORTAL` |

## Subjects

| Document | Read before changing |
| --- | --- |
| [Protocol](docs/architecture/protocol.md) | Messages, the handshake, framing or the send queue |
| [Display](docs/architecture/display.md) | Showing displays, following the client's size, display modes or restoring them |
| [Windows HID driver](docs/architecture/winhid.md) | The driver, its reports, typing text through it, or installing and signing it |
