# Roadmap

Milestones in order; each is usable when it ends. The [requirements](requirements.md#final-version) say what the final version holds. GitHub milestones of the same names track their issues.

## M1 First version

A working remote desktop over the user's channel.

- The protocol and the library's server and client sessions.
- The server built into the desktop app on Windows, macOS and Linux on wlroots compositors, behind a setting, with the app staying in the tray.
- Clients on Windows, macOS, Linux and iOS.
- Hardware H.264 through NSGo Media's codec package.
- Keyboard, mouse and touch input, and the cursor drawn by the client.
- The display following the client to the closest mode the system offers, restored when the session ends.
- Connections saved by name, IP address and port.
- The clipboard's text, images and files on Windows, macOS and Linux servers, both ways, one way or off per connection, and files dropped on the client sent to the server.
- Packages and installers built by `nsgo build`.

## M2 Comfort

- Sound.
- HEVC and AV1, chosen by what both ends support in hardware, or forced per connection.
- Bit rate and frame rate following the link.
- The statistics overlay.

## M3 Reach

- Multiple displays.
- Linux on GNOME and KDE through the desktop portal, and on X11.
- Virtual displays for exact sizes on macOS and Hyprland, while Windows keeps the closest mode until an IddCx driver is worth its signing.
- Drawing the picture on the GPU in the client, without copying hardware decoders' frames once NSGo Media hands them out.

## M4 Complete

- The Android client, once NSGo can load FFmpeg and draw a stream's frames on Android.
- Files of any size sent both ways: picked in or dropped on the client, or sent from the server's tray, with progress and cancel.
