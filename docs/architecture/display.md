# Display

The server's display follows the client's view while a session lasts, and returns to its old mode when it ends. Read this before changing how modes are chosen, set or restored.

## Choosing a mode

The client sends its view's size in physical pixels and its scale after a resize settles, not on every step of a drag; an optional picture scale divides the requested pixel size and applies immediately so users can trade sharpness for larger UI without waiting on a drag settle or altering the host's DPI. The server picks the display mode closest to that size and its aspect ratio, and a scale near the client's where the system has one, as macOS's HiDPI modes. Of modes as close, the current one stays, so a view that already fits changes nothing. The client fits the picture to its view, so a size the display cannot match shows with bars, not stretched.

Exact sizes need a virtual display, which [M3](../roadmap.md#m3-reach) adds; until then the system's own modes bound what the server can match.

## Backends

| System | Sets modes through |
| --- | --- |
| Windows | `ChangeDisplaySettingsEx`, not written to the registry, so a reboot also restores it; the scale stays Windows' own for each size, since setting one writes the registry, so the requested pixel size is scaled by the monitor-to-client DPI ratio to preserve logical UI size |
| macOS | `CGDisplaySetDisplayMode` on the display's modes, HiDPI ones included; a mode it sets outlives the process, so only the journal restores it |
| Linux on wlroots | wlr-output-management on the output at the layout's origin, at its own scale or the client's where that divides the mode into whole logical pixels; Hyprland applies a change only as it next draws, so the server nudges the pointer until it does |
| Linux on X11 | RANDR on the primary output's CRTC, resizing the screen to hold every CRTC; X11 has no scale of an output's own, so only the size follows |

## Restoring

Before the first change in a session, the server writes each display's mode to a journal file. When the session ends, normally or not, it sets them back and deletes the journal. A server starting with a journal left behind, after a crash or a killed process, restores it before serving. A mode it cannot set back, as on an unplugged display, keeps the journal for the next try.

A user may change the mode themselves during a session; restoring still sets the journal's mode, as the session began.
