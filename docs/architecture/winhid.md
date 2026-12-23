# Windows HID driver

Some Windows apps watch for `SendInput` and `SetCursorPos` and refuse to run beside automation. The optional HID driver gives the server a keyboard and mice of its own, so its input takes the hardware path and reads as a device's.

The server uses the driver when it is installed and the server's process, elevated, may open it. Otherwise it uses `SendInput`.

## Install and build

From the repository root, in an elevated prompt:

```sh
go run ./drivers/winhid/cmd/winhid install  # or uninstall, status
```

After changing the driver's source, raise its `DriverVer`, since Windows keeps a package of the version it has. Then rebuild the package with the WDK:

```sh
drivers\winhid\driver\build.cmd
```

Commit `drivers/winhid/amd64` whole, byte for byte, since the catalog hashes the other files.

## Driver

The driver is a UMDF 2 filter over Windows' own Virtual HID Framework, so nothing of the project's runs in the kernel. It takes input reports from SYSTEM and Administrators alone and submits them in order. It knows nothing of remote desktops; keep it that thin, so the built binary rarely changes.

`public.h` holds its contract with `internal/inject`. The contract is versioned, so an older or newer driver is refused instead of misread.

Windows sees three devices:

| Device | Why it is apart |
| --- | --- |
| Keyboard | Reports every key in a bitmap, so any number are held at once |
| Absolute mouse | Places the pointer and never presses |
| Relative mouse | Carries motion, the wheel and every button, so a press made at a placed position and released after motion never changes devices |

Windows reads the devices in no order between them. The injector therefore waits a moment before it turns to another one, or a key could reach an app before the click that focused its field.

## Input without SendInput

While the driver is in use, never call `SendInput` or `SetCursorPos`, not even for text. The injector puts text on the clipboard and presses Ctrl+V, and Windows asks for the text only when an app takes it, so the injector knows the paste landed.

- Clipboard history and monitors are told to skip the pasted text, and the session sees no change.
- The clipboard gets back what it held a moment after the last paste, unless an app took it over. A copy from the client meanwhile is kept for that restore.
- On the secure desktop, where the clipboard must be left alone, the injector types the characters the layout has keys for.

## Signing

No signing key leaves a machine. Installing makes a certificate for that machine alone, trusts its public half, signs the catalog and destroys the private key before going on. It first checks that the catalog still lists the files as built.

This needs neither test signing nor Secure Boot turned off, since the driver runs in user mode. Uninstalling removes the device, its packages and every certificate an install made.
