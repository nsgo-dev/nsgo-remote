# Roadmap

Milestones in order; each is usable when it ends. The [requirements](requirements.md#final-version) say what the final version holds. GitHub milestones of the same names track their issues.

## M1 First version

A working remote desktop over the user's channel.

- The protocol and the library's server and client sessions.
- Servers on Windows, macOS and Linux on wlroots compositors.
- Clients on Windows, macOS, Linux and iOS.
- Hardware H.264 through NSGo Media's codec package.
- Keyboard, mouse and touch input, and the cursor drawn by the client.
- The display following the client to the closest mode the system offers, restored when the session ends.
- Connections by a command's standard input and output, or by a TCP address.
- Packages and installers built by `nsgo build`.

## M2 Comfort

- Sound.
- Clipboard text and images.
- HEVC and AV1, chosen by what both ends support.
- Bit rate and frame rate following the link.
- The statistics overlay.
- The server as a tray app.

## M3 Reach

- Multiple displays.
- Linux on GNOME and KDE through the desktop portal, and on X11.
- Virtual displays for exact sizes.
- The Windows service: sign-in screen, UAC prompts and unattended machines.
- Drawing the picture on the GPU in the client.

## M4 Complete

- File transfer.
- The Android client, once NSGo can load FFmpeg and draw a stream's frames on Android.
