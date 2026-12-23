---
title: Windows HID Driver
description: Install and manage the optional user-mode Windows HID driver so remote input reaches apps that reject SendInput.
group: Go library
order: 2
---

Some Windows applications and games monitor `SendInput` and `SetCursorPos` and refuse synthetic input. NSGo Remote includes an optional user-mode HID driver (`drivers/winhid`) that exposes virtual keyboard and mouse devices so input travels through Windows' hardware HID path.

## Requirements

- 64-bit x86 Windows (`amd64`).
- Elevated administrator privileges to install or uninstall the driver.
- The server uses the HID driver automatically whenever it is installed and the server process runs elevated (as Administrator or SYSTEM); otherwise it falls back to `SendInput`.

## Install, check status, and uninstall

From the repository root in an **elevated** terminal (Run as Administrator):

```sh
go run ./drivers/winhid/cmd/winhid install
go run ./drivers/winhid/cmd/winhid status
go run ./drivers/winhid/cmd/winhid uninstall
```

`status` reports whether the device is installed, started, its Device Manager problem code (`0` when healthy), and its driver store INF name.

## How signing and user-mode execution work

- **User-mode UMDF 2 driver:** Built on Windows' inbox Virtual HID Framework (VHF), so no project code runs in the kernel.
- **No test signing or Secure Boot changes:** Because the driver runs in user mode, you do not need to enable Windows test signing or disable Secure Boot.
- **Machine-local self-signing:** Installing verifies the prebuilt catalog's file hashes, creates a local certificate (`CN=NSGo Remote HID Local Signer`), trusts its public certificate on that machine, signs the catalog, and immediately destroys the private key.
- **Clean removal:** `uninstall` removes the root-enumerated device, its driver store packages, and every certificate created by previous installs.

## Input behavior with the driver

The driver exposes three HID devices—a keyboard, an absolute mouse for positioning, and a relative mouse for motion, wheel, and buttons—and accepts reports only from `SYSTEM` and `Administrators`.

While active, NSGo Remote never calls `SendInput` or `SetCursorPos`. Typed text is placed on the clipboard and pasted with `Ctrl+V` (marking it to skip clipboard history and restoring the previous clipboard afterward); on Windows' secure desktop, text is typed directly with layout keys instead of touching the clipboard.

For driver source details and WDK rebuild steps, see [Windows HID driver architecture](../../../docs/architecture/winhid.md).
