# Windows HID driver

Some Windows apps watch win32k's input events and refuse to run beside automation: `SendInput` shows up as `Keyboard::InjectInput` and `Mouse::InjectInput`, and `SetCursorPos` as `Mouse::UpdateCursorPos` with the reason `SetCursorPos`. NSGo Remote's optional HID driver gives the server a keyboard and mice of its own, so its input travels the hardware path (`hidclass`, `kbdclass` and `mouclass`, then win32k's raw input thread) and reads as a device's. The server uses the driver whenever it is installed and the server's process, elevated, may open it, and `SendInput` otherwise.

## Driver

The driver in `drivers/winhid/driver` is a UMDF 2 upper filter over the inbox Virtual HID Framework. `vhf.sys` is the function driver of a root-enumerated device, set up through `hidvhf.inf`'s `vhfservice` sections; the filter opens the stack below it as a file and creates its HID device there. UMDF 2.25 keeps it running from Windows 10 2004 on.

The filter knows nothing of remote desktops: a device interface, open to SYSTEM and Administrators alone, takes input reports and submits them to VHF in order. Its contract with `internal/inject` lives in `public.h`, versioned so an older or newer driver is refused instead of misread. Keep it this thin so the built binary rarely changes.

One report descriptor has a top-level collection for each report ID, which Windows enumerates as devices of their own:

| ID | Collection | Carries |
| --- | --- | --- |
| 1 | Keyboard | Modifiers and a bitmap of usages 0x04–0xA3, so any number of keys are held at once |
| 2 | Absolute mouse | X and Y from 0 to 32767 across the primary monitor; it never presses |
| 3 | Relative mouse | 16-bit motion, the five buttons, wheel and pan in whole notches |

Every button goes on the relative mouse, so a press made at a placed position and released after deltas never changes devices. Windows reads each collection apart, in no order between them, so the injector waits a moment before a report of another collection than the last; otherwise a key could reach an app before the click that focused its field.

## Text

Typed text never goes through `SendInput`. On the Default desktop the injector puts the text on the clipboard and presses Ctrl+V. The clipboard renders the text only when an app asks for it, so the injector knows the app took it.

Clipboard history and monitoring apps are told to skip it, and the session sees no change while pastes run; a copy from the client meanwhile is kept for the restore. A moment after the last paste the clipboard gets back the text, image or files it held, unless an app took it over. Line breaks and tabs are their keys, as a keyboard's. Where the clipboard must be left alone, on the secure desktop, the injector types the characters the layout has keys for.

## Package and signing

`drivers/winhid/amd64` holds the built package: the DLL, its INF and an unsigned catalog, rebuilt by `build.cmd` with the WDK and committed whole, byte for byte, since the catalog hashes the other two. A changed driver needs a higher `DriverVer`; Windows keeps a package of the version it has.

No signing key leaves a machine. Installing, through the `winhid` package or its command, checks the catalog still lists the files as built and makes a self-signed certificate for this machine with the code signing usage alone. It trusts the public half as a root and a publisher, signs the catalog and destroys the private key before going on. It then installs the package on the device and removes earlier installs' packages and certificates. It needs neither test signing nor Secure Boot turned off: the driver runs in user mode inside WUDFHost, and the kernel side is Microsoft's.

Uninstalling removes the device, the packages and every certificate an install made.
