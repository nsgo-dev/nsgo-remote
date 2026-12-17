# Changelog

## [Unreleased]

The first version: a remote desktop over the channel you already have, in one app for Windows, macOS, Linux and iOS.

- NSGo Remote, the desktop client app, with saved connections, full screen and clear connection errors (#43 by @oneo-me).
- NSGo Remote on iPhone and iPad, with touch as the mouse and a bar of the keys the keyboard lacks (#44 by @oneo-me).
- The server inside NSGo Remote on Windows, macOS and Linux: turned on in its settings, listening on the address and port set there, and kept running in the tray with the window closed; connections are a name, an IP address and a port (#46 by @oneo-me).
- Packages and installers for macOS, Windows and Linux built by `nsgo build`, carrying NSGo Media's FFmpeg libraries and their notices, checked end to end on all three with latency measured (#62 by @oneo-me).
- A statistics overlay of the round trip, end-to-end latency, frame rate, bit rate, codec and dropped frames, toggled from the session window's View menu or Ctrl+Alt+Shift+S, with `Session.Stats` and `SessionView.ShowStats` for embedders (#64 by @oneo-me).
- HEVC and AV1 wherever both ends have them in hardware, H.264 otherwise, and a setting on each connection to force a codec, with `Config.Codec` and `SessionView.Codec` for embedders (#73 by @oneo-me).
- An app icon (#29 by @oneo-me).
- Display capture, VideoToolbox H.264 encoding and the cursor on macOS (#41 by @oneo-me).
- Display capture, HDR desktops included, hardware H.264 encoding and the cursor on Windows (#42 by @oneo-me).
- Display capture, H.264 encoding through VAAPI or OpenH264, and the cursor on Linux wlroots compositors such as Hyprland, following mode changes without restarting the session (#61 by @oneo-me).
- Linux X11 desktops served in pure Go: capture through MIT-SHM as DAMAGE reports changes, the cursor through XFIXES, input through XTEST, the clipboard, and display modes through RANDR that follow the client and are restored (#70 by @oneo-me).
- Input and a display that follows the client's view on macOS (#32 by @oneo-me).
- Input and a display that follows the client's view on Windows (#33 by @oneo-me).
- Input and a display that follows the client's view on Linux wlroots compositors such as Hyprland (#34 by @oneo-me).
- The display's mode set back after a session however it ends, a killed server included (#31 by @oneo-me).
- Keys and mouse buttons the client held released on Windows, macOS, wlroots and X11 servers when a session ends, a broken stream or a killed client included, through the `server.ReleaseInjector` interface (#60 by @oneo-me).
- Reliable remote cursor visibility and hardware pointer movement on macOS and Windows, Windows resolution following that respects DPI, and a reactive `PictureScale` on `client.View` and `client.SessionView` (#53 by @oneo-me).
- Windows secure-desktop following, GDI fallback, display wake and Ctrl+Alt+Del, plus macOS sleeping-display wake and locked-screen loopback Screen Sharing with in-band unlock authentication (#55 by @oneo-me).
- Smooth camera turns in games: while a game hides the server's cursor after a press, the client locks its pointer and sends its mouse motion one for one, whatever the window's size, which Windows, macOS and wlroots servers inject as a mouse does (#57 by @oneo-me).
- The clipboard's text, images and files kept in step both ways with Windows and macOS servers, and files and folders dropped on the session sent to the server's desktop, with progress and cancel for embedders (#58 by @oneo-me).
- The clipboard on Linux wlroots servers such as Hyprland, and a setting on each connection to keep it both ways, one way or off (#65 by @oneo-me).
- Linux servers on GNOME and KDE through the desktop portal, confirmed once, with the display following (#69 by @oneo-me).
- Files and folders of any size sent both ways: picked in the session window or dropped on it for the server's desktop, and sent from the server's tray or `host.Host.SendFiles` to the client's downloads, with progress and cancel on both ends (#63 by @oneo-me).
- The protocol, and the library's server and client sessions over any byte stream (#30 by @oneo-me).
- A client window of any size filled without bars on macOS and Hyprland servers by a virtual display of its exact size, which lasts only as long as the session however it ends, with a server setting and `host.Host.NoVirtualDisplay` to keep the closest mode instead (#74 by @oneo-me).
- Several displays on Windows, macOS and wlroots servers: the session window's bar and View menu switch between them or show all at once mid-session, only the display shown follows the view, and every display changed is restored, through `Session.Displays` and `Session.SelectDisplay` for embedders (#68 by @oneo-me).
- Bit rate and frame rate following the link, from round trips, dropped frames and the send queue's backlog, so a slow link keeps a bounded latency with a softer or slower picture and recovers when the link does, through the optional `server.BitRateEncoder` interface (#66 by @oneo-me).
- The server's sound played on the client in step with the picture, from Windows, macOS and Linux servers, with a setting on each connection and a mute button in the session window, and `NoAudio` for embedders (#72 by @oneo-me).
- Client H.264 decoding through NSGo Media, and `client.View` drawing the picture with a local cursor (#40 by @oneo-me).
- The client drawing the picture on the GPU from the decoder's NV12 planes, falling back to RGBA where it cannot: at 4K 60 fps on an M1 Max it keeps all 60 frames at a fifth of the CPU (#71 by @oneo-me).
- The public headless `host` package, with `Host.Serve` for caller-provided streams, and the reusable `client.SessionView` component (#51 by @oneo-me).
- An optional `InvertScroll` callback on `client.View` and `client.SessionView` to negate mouse wheel deltas (#54 by @oneo-me).
- An optional Windows HID driver, signed on each machine as it installs, through which the server types, pastes text and moves the mouse as a device, without `SendInput` or `SetCursorPos` (#67 by @oneo-me).
