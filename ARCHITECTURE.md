# NSGo Remote architecture

NSGo Remote is a Go library and an app on [NSGo](https://github.com/nsgo-dev/nsgo). A server session captures a display, encodes it, sends it with the cursor over a byte stream and injects the input it receives. A client session decodes the picture into an NSGo view and sends the view's input and size back.

The [requirements](docs/requirements.md) set the scope. What a document here marks as a goal is design, not built.

## Code map

| Package | Responsibility |
| --- | --- |
| `server` | Public server sessions on a stream, sharing one capture, cursor and sound among clients |
| `client` | Public client sessions, the view of the picture and its input, and the view of a connection's lifecycle |
| `host` | Public headless server: the system's backends, the display journal, and sessions on TCP or a caller's streams |
| `app` | The NSGo Remote app, a module of its own: saved connections, session windows, server settings and the tray |
| `internal/wire` | The protocol: handshake, framing, messages and the send queue |
| `internal/transfer`, `internal/folders` | File transfers and clipboard sync for both ends, and the folders received files go to |
| `internal/capture`, `internal/cursor`, `internal/audio` | The picture, the cursor and the sound of each system |
| `internal/encode`, `internal/adapt` | Low-latency encoders on NSGo Media, and the rates that follow the link |
| `internal/inject`, `internal/clipboard` | Input into the server's desktop, and its clipboard |
| `internal/display` | Listing displays, following the client's view, virtual displays and the journal |
| `internal/cover` | The privacy screen: windows over the displays that captures leave out |
| `internal/portal` | GNOME and KDE through the desktop portal, which carries picture, cursor and input in one session |
| `internal/ibus` | Characters GNOME's keyboard layout lacks, typed as an input method types |
| `internal/rfb` | macOS's locked screen, through the Mac's own Screen Sharing |
| `internal/macos`, `internal/windows` | System calls the backends share, through purego and `syscall` |
| `internal/wayland`, `internal/x11`, `internal/dbus`, `internal/pipewire` | Clients the Linux backends share, speaking the wire protocols or loading libpipewire |
| `drivers/winhid` | The optional Windows HID driver and the package that installs it |

NSGo Media owns the FFmpeg binding, the libraries' builds and their packaging.

## Boundaries

**Dependencies**

- Import only NSGo's and NSGo Media's public packages, so the project works with their releases and never forks them.
- Never use cgo or write C; reach systems through purego or `syscall`. The one exception is the HID driver's source, which no Go package builds.
- Keep `host` and `server` free of NSGo, so a headless program can embed the server.
- Keep `server` building for Android without cgo, so a program can cross-compile it. Purego needs cgo there.
- Leave the app's look to `app`: the client's views draw the picture, the cursor and plain overlays, with the caller's labels.

**Network and trust**

- Dial only the address the user saved, and listen only where the settings say, on `127.0.0.1` unless changed. Neither end authenticates or encrypts.
- Connect to the Mac's own Screen Sharing only while its screen is locked.
- Keep the server inside the app, never a program or service of its own, so it runs in the signed-in user's desktop session.
- Write received files only below the folder meant for them, never over an existing file, and remove what a canceled or cut-off transfer wrote.
- Leave the clipboard alone on Windows' secure desktop and at the macOS login window.

**Displays**

- Write a display's old mode to the journal before changing it, and a virtual display before adding it, so even a killed server restores them.
- Darken a display only once a capture is proven to leave the cover out, and never put up one that nobody at the computer could lift: the lift key is watched on a thread of its own, and a cover that does not go ends the process that shows it.
- Let only the controlling session change a display's mode, cover the displays, inject input or write to the server's clipboard and files.

**Latency**

- Bound every queue by frames, not time: capture keeps the newest frame, the encoder takes one at a time, and one picture waits to be sent.
- Send input, cursor and control first, then sound, the picture, and clipboard and files last, so a large frame or transfer never delays a click.
- Reach the reactive graph from session workers only through `Scope.Post`, and never block on it.
- Draw the picture in a `gpu.View` with no view-tree commit per frame, and fall back to `core.Image` where the GPU or decoder cannot.
- Copy the planes out of hardware decoders until NSGo Media hands out their frames ([nsgo-media#104](https://github.com/nsgo-dev/nsgo-media/issues/104)).

## Core flows

**Connect.** The client opens a stream and both ends shake hands, agreeing on a version, a codec and the features both have. The server takes the client as its controller, or as a read-only viewer where it allows several sessions, and refuses it when full. By default it takes one session at a time, and a client that reconnects waits for its old session to restore the display.

**Stream.** One capture runs while any client is connected and feeds one encoder per codec in use. Each client's queue replaces a waiting picture with the newest, so a slow client delays neither capture nor the others. The server keeps the last frame, so a client that joins or misses a picture while the screen is still gets it at once. When a link falls behind, the server lowers the bit rate, then the frame rate, and raises them again once it clears.

**Follow.** The controlling client sends its view's size, and the server gives the display shown the closest mode, [turned](docs/architecture/display.md#turning-the-display) where that fits far better, or a [virtual display](docs/architecture/display.md#virtual-displays) of that size. Each picture carries its own size, so the client needs no notice of the change.

**Control.** Keys travel as physical keys and text as characters, so neither end needs the other's layout. On GNOME, an IBus engine stands in for the user's own while text needs it, and characters no field takes are left out, never typed as other keys. The pointer travels as a position in the picture, or as raw motion while a game hides the cursor. The client draws the cursor itself, so it moves without waiting for a picture.

**Sound.** The client delays sound to match the picture and corrects clock drift by its playback rate instead of skipping.

**End.** A closed stream, missed heartbeats or either user ends a session. When the controlling session ends, the server releases the keys and buttons it holds and restores the display. A viewer that leaves changes nothing for the others.

## Data and state

The server keeps two files in the user's state directory: the display journal and, on GNOME and KDE, the portal's restore token, which spares the user its dialog next time. Clipboard files from the other end live in a temporary folder for the length of the session. The app keeps its connections and settings in NSGo's storage. The protocol carries no state between sessions.

## Verification

`go tool nsgo test` covers the protocol, the sessions and the host over in-memory streams with fake displays, and the X11, portal and D-Bus code against fake servers. The picture's shader runs on NSGo's software device there, and on Metal with `-target macos`.

What a fake cannot show runs on a real desktop. These tests type into windows, change the display's mode, stream the desktop and use the clipboard, so leave the machine alone while they run:

| Desktop | Command |
| --- | --- |
| macOS | `NSGO_REMOTE_MACOS=1 go test -p 1 ./host ./internal/... -run Mac` |
| Windows 11, in the desktop's session | `set NSGO_REMOTE_WINDOWS=1&& go test -p 1 ./host ./client ./internal/... -run Windows` |
| Hyprland, with foot installed | `NSGO_REMOTE_LINUX=1 go test -p 1 ./host ./client ./internal/... -run Linux` |
| Sway, which may be headless, with one output | `NSGO_REMOTE_SWAY=1 go test -p 1 ./host ./internal/... -run Sway` |
| X11, on the display `DISPLAY` names | `NSGO_REMOTE_X11=1 go test -p 1 ./host ./internal/... -run X11` |
| GNOME or KDE, with foot installed | `NSGO_REMOTE_PORTAL=1 go test -p 1 ./host -run Portal` |

- Set `NSGO_MEDIA_FFMPEG` to the folder of [NSGo Media's FFmpeg](https://nsgo.dev/media/docs/core/ffmpeg/) where the system has none it can load.
- On GNOME and KDE, confirm the portal's dialog once. Xvfb cannot change modes, so test X11 on a real Xorg or its dummy driver, which cannot turn the display.
- Run the Windows tests elevated to inject through the [HID driver](docs/architecture/winhid.md#install-and-build).

To test the app against a running server, set `NSGO_REMOTE_ADDRESS` to its address and run `go tool nsgo test -run TestRemote` in `app`. With `-target ios_simulator`, it types and taps too; pass that variable through `-env`, and `NSGO_MEDIA_FFMPEG` naming the unpacked simulator frameworks. [Performance](docs/architecture/performance.md) says how to measure latency and drawing.

## Subjects

| Document | Read before changing |
| --- | --- |
| [Protocol](docs/architecture/protocol.md) | Messages, the handshake, framing or the send queue |
| [Display](docs/architecture/display.md) | Showing displays, following the client's size, virtual displays or restoring them |
| [Performance](docs/architecture/performance.md) | Capture, encoding, the send queue or drawing the picture |
| [Windows HID driver](docs/architecture/winhid.md) | The driver, its reports, typing text through it, or installing and signing it |
