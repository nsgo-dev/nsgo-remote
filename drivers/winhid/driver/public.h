// The contract between the NSGo Remote HID driver and the programs that
// feed it, which internal/inject mirrors in Go. Change it only with a new
// interface version.
#pragma once

// {A9F5168B-4945-45F6-9939-2BE5C4B376F6}, the device interface programs
// open, restricted to SYSTEM and Administrators by the INF.
DEFINE_GUID(GUID_DEVINTERFACE_NSGO_REMOTE_HID,
    0xa9f5168b, 0x4945, 0x45f6, 0x99, 0x39, 0x2b, 0xe5, 0xc4, 0xb3, 0x76, 0xf6);

#define NSGO_HID_INTERFACE_VERSION 1

// IOCTL_NSGO_HID_VERSION returns the interface version as a ULONG.
#define IOCTL_NSGO_HID_VERSION CTL_CODE(FILE_DEVICE_UNKNOWN, 0x800, METHOD_BUFFERED, FILE_READ_ACCESS)

// IOCTL_NSGO_HID_SUBMIT takes input reports back to back, each starting
// with its report ID and as long as that ID's report, and submits them in
// order; a malformed buffer submits none.
#define IOCTL_NSGO_HID_SUBMIT CTL_CODE(FILE_DEVICE_UNKNOWN, 0x801, METHOD_BUFFERED, FILE_WRITE_ACCESS)

#define NSGO_HID_REPORT_KEYBOARD 1 // modifiers, then a bitmap of usages 0x04-0xA3
#define NSGO_HID_REPORT_ABSOLUTE 2 // buttons, X and Y 0-32767, wheel, pan
#define NSGO_HID_REPORT_RELATIVE 3 // buttons, X and Y -32767-32767, wheel, pan

#define NSGO_HID_KEYBOARD_SIZE 22
#define NSGO_HID_POINTER_SIZE 8
