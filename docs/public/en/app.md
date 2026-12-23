---
title: Using the App
description: Display following, virtual displays, codecs, sound, clipboard modes, file transfers, read-only sharing, statistics, locked screens, and iOS controls.
group: Using NSGo Remote
order: 4
---

NSGo Remote adapts the server's display, video quality, and input to the device you connect from.

## Display following and virtual displays

When viewing a single display, the controlling client sends its window's physical pixel size and scale once resizing settles. The server adjusts the shown display to fit and restores the original mode as soon as the session ends—even after a crash, using a disk-backed display journal.

When no physical display mode matches the window's exact pixels, NSGo Remote can stand in a virtual display so the picture fills your window without black bars. Toggle **Match the window's size with a virtual display** in **Settings** on macOS and Linux (enabled by default):

| Server OS | Behavior |
| --- | --- |
| macOS | Creates a `CGVirtualDisplay` at the client window's exact size, mirrored by the physical display. |
| Hyprland | Adds a headless output of the exact size that takes over the shown output's workspace. |
| Windows and other Linux desktops | Switches to the closest available display mode (no virtual display). |

## Choosing a display

When a server has multiple monitors, select a specific display or **All displays** from the **Display** menu in the session toolbar or **View > Display** in the application menu.

- Switching displays keeps the current session running.
- Only a single display follows the window size. **All displays** composites every monitor side by side into one picture.

## Video codecs and adaptive quality

Edit a saved connection to pick its **Codec**:

- **Automatic** (default) — negotiates the best hardware codec supported by both ends.
- **H.264**, **HEVC**, or **AV1** — forces that codec (allowing software fallback on devices without hardware support; fails if either end cannot encode or decode it).

While streaming, NSGo Remote monitors round-trip time, dropped frames, and send-queue wait time. When the link falls behind, it lowers the bit rate first and then the frame rate, raising both back up once the link clears.

## Sound

Enable or disable **Sound** per saved connection (on by default), or mute and unmute live from the session toolbar or **View > Sound**.

The client delays audio playback to stay aligned with the video picture and adjusts playback rate slightly to correct clock drift without skipping.

## Clipboard

NSGo Remote syncs text, images, and copied files. Choose a per-connection **Clipboard** mode when adding or editing a connection:

| Mode | Behavior |
| --- | --- |
| **Both ways** (default) | Syncs copies in both directions. |
| **To the server only** | Sends your local copies to the server without reading the server's clipboard. |
| **From the server only** | Receives copies from the server without sending your local clipboard. |
| **Off** | Keeps both clipboards separate. |

Copied files transfer immediately when copied rather than on paste. If a clipboard copy's files exceed the clipboard size cap, NSGo Remote still syncs any accompanying text and skips the files—use file transfers for large files or folders. Clipboard sync is paused on Windows' secure desktop and at the macOS login window.

## File transfers

Transfer files and folders of any size in either direction without using the clipboard:

- **Client to server:** Drag and drop files or folders onto the session window, or click **Send files** in the session toolbar. Files land on the server's desktop.
- **Server to client:** Choose **Send files…** from the server's tray menu. Files land in the desktop client's Downloads folder (iOS clients do not receive server-pushed files).
- **Progress and cancel:** Running transfers appear at the bottom right of the session window and in the server's tray menu. Either end can cancel a transfer; canceled or interrupted transfers delete partial files. Existing files are never overwritten—conflicts receive a numbered name beside them.

## Read-only mode and multiple connections

- **Server read-only:** Turn on **Read-only** in **Settings** to block keyboard, mouse, display changes, clipboard sync, and file drops for every connecting client.
- **Client read-only:** Turn on **Read-only** on a saved connection to join without control (and with clipboard and incoming files off by default). While connected to a controllable session, click the eye button in the toolbar or choose **View > Read-only** to toggle local read-only mode live.
- **Multiple connections:** By default, a server accepts one session at a time. Turn on **Allow multiple connections** in **Settings** to let multiple clients connect concurrently—at most one controls the desktop while the rest watch as read-only viewers.

## Statistics overlay

Press `Ctrl+Alt+Shift+S` or choose **View > Statistics** in a session window to toggle the live overlay showing round trip, latency, frame rate, bit rate, active codec, and dropped frames.

## Locked screens

- **macOS:** When the Mac's screen is locked, the server prompts the controlling client for macOS credentials and streams the Mac's built-in Screen Sharing over the same connection until unlocked.
- **Windows:** Because the NSGo Remote app runs in the signed-in user's desktop session rather than as a system service, the app cannot reach Windows' lock screen or secure desktop. Programs that embed the Go library with system privileges can handle Ctrl+Alt+Del via `SendSAS` (see [Go Library](library.md)).

## iPhone and iPad controls

On iOS and iPadOS, sessions run full screen in immersive mode with floating buttons in the top-right corner for **Keyboard**, **Read-only** (when controllable), and **Disconnect**.

| Gesture | Action |
| --- | --- |
| Tap | Left click (a quick nearby second tap clicks the same spot to double-click) |
| Two-finger tap | Right click |
| One-finger drag | Hold left button and drag |
| Two-finger drag | Scroll |
| Pinch | Zoom and pan the view |

Tapping **Keyboard** opens the system keyboard with an accessory bar above it containing `Esc`, `Tab`, sticky modifiers (`Ctrl`, `Alt`, `Cmd/Win`—tap to hold for the next key), and arrow keys.
