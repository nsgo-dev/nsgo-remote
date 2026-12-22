# Display

The server's display follows the controlling client's view while a session lasts, and returns to its old mode when it ends. Read this before changing how displays are shown, or how modes are chosen, set or restored.

## Choosing a display

The server shows one display at a time, the primary one first, or all of them in one picture. Capture, the cursor and input share the choice, so each places what it handles on the display shown; switching reopens capture and the cursor without ending active sessions. A sole session, the controlling session, or the host itself can switch displays; when multiple read-only viewers are attached without a controller, they share the active display without overriding one another.

All displays are drawn into one picture at their places in the desktop, at the finest display's pixel density, scaled down to what hardware encoders take, at most 4096 pixels a side. A pointer position maps to the display under it, so the cursor and input cross from one display to the next as at the machine. Composing copies each display's frame on the CPU, so this mode costs more than a single display.

Only a single display shown to a controlling session follows the client's view; read-only sessions and all displays at once follow nothing, since viewers should not alter the host's display and one view cannot fit several displays' modes.

## Choosing a mode

The client sends its view's size in physical pixels and its scale after a resize settles, not on every step of a drag; an optional picture scale divides the requested pixel size and applies immediately, so users trade sharpness for larger UI without altering the host's DPI.

The server picks the display mode closest to that size and its aspect ratio, and a scale near the client's where the system has one, as macOS's HiDPI modes. Elsewhere than on macOS it compares logical sizes, converting the view's pixels to each mode's scale, so a HiDPI client's window keeps changing the mode even where it has more pixels than any; the client's scale, which is sharper, wins only among sizes about as close. Of modes as close, the current one stays, so a view that already fits changes nothing. The client fits the picture to its view, so a size the display cannot match shows with bars, not stretched, unless a virtual display matches it.

A mode that cannot be set leaves the session running at the display's own; the host hears why, once per reason, and the app's settings show it.

## Virtual displays

Where no mode has the view's exact pixels, the server adds a virtual display of that size and scale in the shown display's stead, so the picture fills the view without bars; a view a mode fits again removes it. Capture, the cursor and input show the virtual display wherever they would show the one it stands in for, and clients see it under that display's ID and name. Only a single display shown gets one: showing all, or another, removes it. A server setting turns them off, leaving the closest mode.

| System | Stands in through |
| --- | --- |
| macOS | `CGVirtualDisplay`, a private CoreGraphics class, which the physical display mirrors, so the desktop and its menu bar draw on it. Only through AppKit's event loop does CoreGraphics learn a new display's modes, so a process without one, as a headless host, keeps the closest mode |
| Linux on Hyprland | A headless output added through Hyprland's socket, since wlroots has no protocol that adds outputs, swapped with the shown output's workspace; at the client's scale where that divides it into whole logical pixels |
| Windows and other Linux desktops | Nothing: the closest mode, as Windows would need an IddCx driver and its signing |

## Backends

| System | Sets modes through |
| --- | --- |
| Windows | `ChangeDisplaySettingsEx`, not written to the registry, so a reboot also restores it; the scale stays Windows' own for each size, since setting one writes the registry |
| macOS | `CGDisplaySetDisplayMode` on the display's modes, HiDPI ones included; a mode it sets outlives the process, so only the journal restores it |
| Linux on GNOME | Mutter's DisplayConfig on the primary monitor, the one to share in the portal's dialog, applied temporarily so GNOME neither saves it nor asks to keep it, at a scale the mode supports near the monitor's, the client's or 1 |
| Linux on KDE | `kscreen-doctor`, since KWin keeps its output management protocol to its own programs; the scale stays, as KDE's portal takes pointer positions in logical units |
| Linux on wlroots | wlr-output-management on the output shown, at its own scale, or the client's or 1 where that divides the mode into whole logical pixels, a mode of exactly the view's pixels first; Hyprland applies a change only as it next draws, so the server nudges the pointer until it does |
| Linux on X11 | RANDR on the primary output's CRTC, the only display an X11 server shows, resizing the screen to hold every CRTC; X11 has no scale of an output's own, so only the size follows, at the desktop's scale as `Xft.dpi` tells it, else 1 |

## Restoring

Before it first changes a display, the server writes that display's mode to a journal file, and a virtual display before it adds one. Switching to another display, or the controlling session ending normally or not, removes the virtual display, sets every journaled display back and deletes the journal; disconnecting a read-only viewer never restores or disturbs an active controlling session's display. A crash removes a macOS virtual display with the process, while a Hyprland headless output waits for the journal.

A server starting with a journal left behind, after a crash or a killed process, restores it before serving. A mode it cannot set back, as on an unplugged display, keeps the journal for the next try.

A user may change the mode themselves during a session; restoring still sets the journal's mode, as the session began.

## Input on several displays

Each system takes pointer positions in its own desktop space: points on macOS, logical pixels on wlroots, which places a virtual pointer on each output, and on KDE's portal, the stream's pixels on GNOME's, and the virtual desktop on Windows. Windows' HID driver is assumed to span the virtual desktop as SendInput does; that is untested on more than one monitor.
