// Package winhid installs NSGo Remote's HID driver on 64-bit Windows: a
// UMDF 2 driver over the inbox Virtual HID Framework that gives the server
// a keyboard and mice of its own, so its input reaches apps as a device's
// rather than as SendInput's. The package carries the prebuilt, unsigned
// driver package; installing signs its catalog with a certificate made for
// the machine, whose private key is destroyed once it signed.
//
// Installing and uninstalling need an elevated administrator. The server
// uses the driver whenever it is installed and the server's process, also
// elevated, may open it.
package winhid

import "errors"

// HardwareID is the hardware ID of the root-enumerated device the driver
// runs on.
const HardwareID = `Root\NSGoRemoteHid`

// SignerSubject is the subject of the certificates installs make, by which
// later installs and uninstalls find and remove them.
const SignerSubject = "CN=NSGo Remote HID Local Signer"

// ErrUnsupported reports a system the driver is not built for.
var ErrUnsupported = errors.New("winhid: the driver runs only on 64-bit x86 Windows")

// State is how the driver's device is on this machine.
type State struct {
	// Installed says a device of the driver exists.
	Installed bool
	// Problem is the device's Device Manager problem code, 0 when it
	// works; Started says it runs.
	Problem uint32
	Started bool
	// InfName is the driver package in the driver store, such as
	// oem12.inf.
	InfName string
}
