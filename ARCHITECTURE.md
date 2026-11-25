# NSGo Remote architecture

NSGo Remote is a Go module on [NSGo](https://github.com/nsgo-dev/nsgo). A server session captures a display, encodes it, sends it with the cursor over a byte stream and injects the input it receives. A client session decodes the picture into an NSGo view and sends the view's input and size back. The protocol, the two sessions, the server program, the display journal, `client.View` with NSGo Media's H.264 decoder, the macOS and Windows servers (capture, hardware H.264 encoding, cursor, injection and display modes), the injection and display modes of Linux wlroots compositors, and the client app are built, on interfaces the remaining platform capture and cursor backends are yet to fill: this document is the design the [roadmap](docs/roadmap.md) builds, and [requirements](docs/requirements.md) say what it must do.

## Code map

| Package | Responsibility |
| --- | --- |
| `server` | The public server session: `Serve` on a stream, one session at a time, the display restored as it ends |
| `client` | The public client session on a stream, and `View`, the component that draws the picture and the cursor and takes input |
| `internal/wire` | The protocol: the handshake, framing, messages and the send queue's priorities ([protocol](docs/architecture/protocol.md)) |
| `internal/capture` | Frames of a display, one backend per system: DXGI Desktop Duplication, ScreenCaptureKit, wlr-screencopy |
| `internal/encode` | Low-latency video encoders backed by NSGo Media's codec package |
| `internal/inject` | Input into the server's session: `SendInput`, `CGEvent`, wlroots virtual pointer and keyboard |
| `internal/display` | Listing and setting display modes, and the journal that restores them ([display](docs/architecture/display.md)) |
| `internal/cursor` | The cursor's shape and position on each system |
| `internal/macos` | The CoreFoundation and CoreGraphics calls the macOS backends share, through purego |
| `internal/windows` | The Win32 calls the Windows backends share, through `syscall`, in a process aware of each monitor's DPI |
| `internal/wayland` | A Wayland client on the wire protocol, which the Linux backends share |
| `cmd/nsgo-remote` | The server program: `serve` on standard input and output or on a listening address |
| `app` | NSGo Remote, the client app: saved connections, the session window on desktops or the whole screen on iOS with the software keyboard's bar, a Go module of its own |

Video encoding and decoding come from NSGo Media's public codec package, which owns the FFmpeg binding, the libraries' builds and their packaging.

## Boundaries

- Import only NSGo's and NSGo Media's public packages, so the module works with their releases and never forks them.
- Never use cgo or write C; reach systems through purego or `syscall`.
- Never open a network connection on the user's behalf. The server listens only where it is told, on `127.0.0.1` unless given another address, and authenticates and encrypts nothing.
- Keep every queue bounded by frames, not time: capture keeps the newest frame, the encoder takes one at a time, and the send queue holds at most one picture frame behind input and control.
- Send input, cursor and control before picture data, so a large frame never delays a click.
- Write a display's old mode to the journal before changing it, so a crash, a lost stream or a killed process still restores it.
- Leave the client app's look to `app`: `client.View` draws only the picture and the cursor.
- The reactive graph belongs to NSGo's engine goroutine; session workers reach it only through `Scope.Post` and never block on it.
- Draw the picture through `core.Image`'s pixel buffers until the GPU path of [M3](docs/roadmap.md#m3-reach), as NSGo Media does.

## Core flows

**Connect.** The client opens a stream, by running a command on desktops or dialing a TCP address, and hands it to a client session. The app runs the command through `/bin/sh`, or on Windows hands the line to its program to parse, and keeps the end of its standard error to say why it failed. The handshake exchanges versions, the codecs each end supports and the client's view size and scale. A server that already has a session refuses the new one.

**Follow.** The client sends its view's size in pixels and its scale whenever they settle. The server journals the current mode and sets the closest one the display offers; the picture's units carry its new size, and the client fits the picture to its view.

**Stream.** Capture delivers the newest frame when the screen changes; the encoder turns it into an access unit tuned for latency, with no B-frames. A frame the send queue cannot take yet is replaced by the next one. When the client's decoder fails or frames were dropped, it asks for a keyframe.

**Input.** The client view turns keys into physical key codes and typed text, and touches into mouse actions. The server injects them into its session in order.

**End.** Closing either end, a broken stream or a missed heartbeat ends the session; the server restores every mode in the journal and clears it. A server starting with a journal left behind restores it first.

## Data and state

The server keeps only the display journal, in the user's state directory. The client app stores its saved connections in NSGo's storage. The protocol carries no state between sessions.

## Verification

`internal/wire` and the sessions have headless tests over in-memory pipes with fake capture, injection and displays. Capture, injection and display modes are tested on real machines: Windows 11 through `ssh pc`, Linux on Omarchy's Hyprland through `ssh linux`, and macOS locally, where the server program's tests type into TextEdit and change the display's mode when `NSGO_REMOTE_MACOS` is set, on Hyprland into foot terminals with `NSGO_REMOTE_LINUX`, and on Windows into a window of their own with `NSGO_REMOTE_WINDOWS`, from the desktop's session since SSH's has no desktop. Choosing modes and the HID usages are shared by the backends and tested headless. End-to-end latency is measured on each server with a desktop client.

## Subjects

| Document | Read before changing |
| --- | --- |
| [Protocol](docs/architecture/protocol.md) | Messages, the handshake, framing or the send queue |
| [Display](docs/architecture/display.md) | Following the client's size, display modes or restoring them |
