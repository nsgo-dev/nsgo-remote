# Display

The server's display follows the controlling client's view while a session lasts, and returns to its old mode when it ends.

## Choosing a display

The server shows one display, or all of them in one picture. Capture, the cursor and input share that choice, so each places what it handles on the display shown. Switching reopens capture and the cursor without ending a session.

The picture of all displays keeps their places in the desktop, at the finest display's pixel density, scaled down to what hardware encoders take. Composing copies every display's frame on the CPU, so it costs more than showing one.

Only a single display follows the view, since one view cannot fit several displays' modes.

## Choosing a mode

The client sends its view's size in physical pixels, and its scale, once a resize settles. The server takes the mode closest in size and shape, and among those as close keeps the current one, so a view that already fits changes nothing. The client then fits the picture to its view with bars, never stretched.

macOS has HiDPI modes, so there the mode's scale counts in the choice. The other systems compare logical sizes instead. Otherwise the window of a HiDPI client, which has more pixels than any mode, would always get the largest one.

A client may keep the server's displays as they are by sending no size, as a phone does whose shape would rearrange the windows there. The server then follows nothing, whichever display that client shows, and other clients' sessions follow as before.

It may change its mind during a session: an empty size after a real one gives the display its own mode back, as the session's end would. A server from before that ignores the empty size, so the client then asks for the size of the display's own mode, where that server lists its displays.

What only covers the view, such as a phone's keyboard, is no resize. The client moves the picture instead, since every key pressed would otherwise rearrange the windows twice.

A fixed monitor has no mode of a phone's upright shape, and the closest one is small and nearly square. It still serves an upright phone best: more of the desktop's width is in sight at once than of a wide mode with text as large. Turning the phone changes the mode.

Fitted, a monitor's text is too small to read on an upright phone, so the client can open the picture as large as fills the view and let the finger move it.

The server tells a client when no size it sends has an effect, as on a display with a single mode, so that an app need not offer the choice. A mode that cannot be set leaves the session running at the display's own, and the app's settings say why.

Behind a desktop portal, the display keeps its mode until the first picture comes, and altogether where the user shares it for viewing only. A mode set earlier would flicker in front of someone who only lets others watch, and takes the stream away as it opens. Setting it later costs one reopened portal session, which the restore token spares the user from confirming; one who had the portal not remember the choice confirms again.

GNOME's portal (seen in xdg-desktop-portal 1.21.1) can block for over a minute when any client leaves the session bus while the portal opens a stream. So whatever here uses the session bus during a session keeps its connection, and a portal that does not answer ends the session with an error instead of keeping the client waiting.

## Virtual displays

Where no mode has the view's exact pixels, the server adds a virtual display of that size in the shown display's stead, so the picture fills the view without bars. Clients see it under the ID and name of the display it stands in for. A server setting turns this off.

| System | Stands in through |
| --- | --- |
| macOS | `CGVirtualDisplay`, a private CoreGraphics class, which the physical display mirrors |
| Hyprland | A headless output that takes over the shown output's workspace, added through Hyprland's socket, since wlroots has no protocol for it |
| Windows and other Linux desktops | Nothing; Windows would need an IddCx driver and its signing |

CoreGraphics learns a new display's modes only through AppKit's event loop. A macOS process without one, such as a headless host, keeps the closest mode.

## Backends

| System | Sets modes through | Constraint |
| --- | --- | --- |
| Windows | `ChangeDisplaySettingsEx` | Never writes the registry, so a reboot also restores the mode; the scale stays Windows' own, since setting it would |
| macOS | `CGDisplaySetDisplayMode` | The mode outlives the process, so only the journal restores it |
| GNOME | Mutter's DisplayConfig | Follows with the primary monitor, the one to share in the portal's dialog; applied as temporary, so GNOME neither saves it nor asks to keep it |
| KDE | `kscreen-doctor` | KWin keeps its own protocol to its programs; the scale stays, as KDE's portal takes pointer positions in logical units |
| wlroots | wlr-output-management | The scale must divide the mode into whole logical pixels; Hyprland applies a change only as it next draws, so the server nudges the pointer |
| X11 | RANDR | Shows only the primary output, and has no scale per output, so only the size follows |

## Restoring

The journal is a file, so it outlives the process. The server writes a display's mode to it before the first change, and a virtual display before adding it. Ending the controlling session, or switching to another display, restores what the journal holds.

A server that finds a journal left behind, after a crash or a killed process, restores it before it serves. A mode it cannot set back, as on an unplugged display, keeps the journal for the next try. macOS removes a virtual display with the process that made it, while a headless output on Hyprland waits for the journal.

Restoring sets the mode from before the session, even when the user changed it meanwhile.

## Input on several displays

Each system takes pointer positions in a desktop space of its own:

| System | Positions are in |
| --- | --- |
| Windows | The virtual desktop's pixels |
| macOS | Points |
| wlroots | Logical pixels, through a virtual pointer on each output |
| GNOME's portal | The stream's pixels |
| KDE's portal | Logical pixels |

The Windows HID driver is assumed to span the virtual desktop as `SendInput` does, which is untested on more than one monitor.
