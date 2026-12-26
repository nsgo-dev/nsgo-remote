### Added

- Share Windows and macOS desktops, and Linux ones on GNOME, KDE, X11 or wlroots. (#41, #42, #61, #69, #70, #79, #98, #100, #103 by @oneo-me)
- Match the display to the client's window, and restore it when the session ends. (#31, #32, #33, #34, #53, #82 by @oneo-me)
- Fit any window size exactly with a virtual display on macOS and Hyprland. (#74 by @oneo-me)
- Keep the display's own mode instead of following the client's window with `host.Host.KeepDisplay`. (by @houko)
- Show one of several displays, or all of them, and switch during a session. (#68 by @oneo-me)
- Let one client control while others watch, or make a server or connection read-only. (#81, #99, #101 by @oneo-me)
- Unlock a locked Mac from the client, and reach the Windows secure desktop from a privileged host. (#55 by @oneo-me)
- Tell a locked Mac without Screen Sharing from other failures with `server.ErrScreenSharingUnavailable`. (#104 by @houko)
- Hide a Mac's own displays while a client controls it, until the session ends or someone there holds Esc. (#110, #111 by @houko)
- Show a Mac's screen as a session starts even while nothing on it changes. (#111 by @houko)
- Send input as a real keyboard and mouse would with an optional Windows driver. (#67 by @oneo-me)
- Tell a session whose video encoder failed from other ends with `server.ErrEncoder`. (#97 by @houko)
