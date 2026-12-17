// NSGo Remote HID: a UMDF 2 filter over the Virtual HID Framework (vhf.sys)
// that hands the input reports a program writes to its device interface to
// VHF, which makes them a keyboard's and two mice's. It knows nothing of
// remote desktops.

#include <windows.h>
#include <wdf.h>
#include <initguid.h>
#include <vhf.h>

#include "public.h"

DRIVER_INITIALIZE DriverEntry;
EVT_WDF_DRIVER_DEVICE_ADD EvtDeviceAdd;
EVT_WDF_DEVICE_PREPARE_HARDWARE EvtPrepareHardware;
EVT_WDF_DEVICE_RELEASE_HARDWARE EvtReleaseHardware;
EVT_WDF_IO_QUEUE_IO_DEVICE_CONTROL EvtIoDeviceControl;
EVT_WDF_DEVICE_FILE_CREATE EvtFileCreate;

typedef struct _DEVICE_CONTEXT {
    WDFIOTARGET Lower; // a file on the stack below, through which VHF works
    VHFHANDLE Vhf;
} DEVICE_CONTEXT, *PDEVICE_CONTEXT;

WDF_DECLARE_CONTEXT_TYPE_WITH_NAME(DEVICE_CONTEXT, GetDeviceContext)

// One top-level collection per report ID: a keyboard of every key in a
// bitmap, so any number are held at once; a mouse at absolute positions;
// and a mouse of relative motion, for games that read raw input.
static const UCHAR ReportDescriptor[] = {
    0x05, 0x01,             // Usage Page (Generic Desktop)
    0x09, 0x06,             // Usage (Keyboard)
    0xA1, 0x01,             // Collection (Application)
    0x85, NSGO_HID_REPORT_KEYBOARD,
    0x05, 0x07,             //   Usage Page (Keyboard/Keypad)
    0x19, 0xE0,             //   Usage Minimum (Left Control)
    0x29, 0xE7,             //   Usage Maximum (Right GUI)
    0x15, 0x00,             //   Logical Minimum (0)
    0x25, 0x01,             //   Logical Maximum (1)
    0x75, 0x01,             //   Report Size (1)
    0x95, 0x08,             //   Report Count (8)
    0x81, 0x02,             //   Input (Data, Variable, Absolute)
    0x19, 0x04,             //   Usage Minimum (A)
    0x29, 0xA3,             //   Usage Maximum (0xA3)
    0x95, 0xA0,             //   Report Count (160)
    0x81, 0x02,             //   Input (Data, Variable, Absolute)
    0xC0,                   // End Collection

    0x05, 0x01,             // Usage Page (Generic Desktop)
    0x09, 0x02,             // Usage (Mouse)
    0xA1, 0x01,             // Collection (Application)
    0x85, NSGO_HID_REPORT_ABSOLUTE,
    0x09, 0x01,             //   Usage (Pointer)
    0xA1, 0x00,             //   Collection (Physical)
    0x05, 0x09,             //     Usage Page (Button)
    0x19, 0x01,             //     Usage Minimum (1)
    0x29, 0x05,             //     Usage Maximum (5)
    0x15, 0x00,             //     Logical Minimum (0)
    0x25, 0x01,             //     Logical Maximum (1)
    0x75, 0x01,             //     Report Size (1)
    0x95, 0x05,             //     Report Count (5)
    0x81, 0x02,             //     Input (Data, Variable, Absolute)
    0x75, 0x03,             //     Report Size (3)
    0x95, 0x01,             //     Report Count (1)
    0x81, 0x03,             //     Input (Constant)
    0x05, 0x01,             //     Usage Page (Generic Desktop)
    0x09, 0x30,             //     Usage (X)
    0x09, 0x31,             //     Usage (Y)
    0x16, 0x00, 0x00,       //     Logical Minimum (0)
    0x26, 0xFF, 0x7F,       //     Logical Maximum (32767)
    0x75, 0x10,             //     Report Size (16)
    0x95, 0x02,             //     Report Count (2)
    0x81, 0x02,             //     Input (Data, Variable, Absolute)
    0x09, 0x38,             //     Usage (Wheel)
    0x15, 0x81,             //     Logical Minimum (-127)
    0x25, 0x7F,             //     Logical Maximum (127)
    0x75, 0x08,             //     Report Size (8)
    0x95, 0x01,             //     Report Count (1)
    0x81, 0x06,             //     Input (Data, Variable, Relative)
    0x05, 0x0C,             //     Usage Page (Consumer)
    0x0A, 0x38, 0x02,       //     Usage (AC Pan)
    0x81, 0x06,             //     Input (Data, Variable, Relative)
    0xC0,                   //   End Collection
    0xC0,                   // End Collection

    0x05, 0x01,             // Usage Page (Generic Desktop)
    0x09, 0x02,             // Usage (Mouse)
    0xA1, 0x01,             // Collection (Application)
    0x85, NSGO_HID_REPORT_RELATIVE,
    0x09, 0x01,             //   Usage (Pointer)
    0xA1, 0x00,             //   Collection (Physical)
    0x05, 0x09,             //     Usage Page (Button)
    0x19, 0x01,             //     Usage Minimum (1)
    0x29, 0x05,             //     Usage Maximum (5)
    0x15, 0x00,             //     Logical Minimum (0)
    0x25, 0x01,             //     Logical Maximum (1)
    0x75, 0x01,             //     Report Size (1)
    0x95, 0x05,             //     Report Count (5)
    0x81, 0x02,             //     Input (Data, Variable, Absolute)
    0x75, 0x03,             //     Report Size (3)
    0x95, 0x01,             //     Report Count (1)
    0x81, 0x03,             //     Input (Constant)
    0x05, 0x01,             //     Usage Page (Generic Desktop)
    0x09, 0x30,             //     Usage (X)
    0x09, 0x31,             //     Usage (Y)
    0x16, 0x01, 0x80,       //     Logical Minimum (-32767)
    0x26, 0xFF, 0x7F,       //     Logical Maximum (32767)
    0x75, 0x10,             //     Report Size (16)
    0x95, 0x02,             //     Report Count (2)
    0x81, 0x06,             //     Input (Data, Variable, Relative)
    0x09, 0x38,             //     Usage (Wheel)
    0x15, 0x81,             //     Logical Minimum (-127)
    0x25, 0x7F,             //     Logical Maximum (127)
    0x75, 0x08,             //     Report Size (8)
    0x95, 0x01,             //     Report Count (1)
    0x81, 0x06,             //     Input (Data, Variable, Relative)
    0x05, 0x0C,             //     Usage Page (Consumer)
    0x0A, 0x38, 0x02,       //     Usage (AC Pan)
    0x81, 0x06,             //     Input (Data, Variable, Relative)
    0xC0,                   //   End Collection
    0xC0,                   // End Collection
};

NTSTATUS DriverEntry(_In_ PDRIVER_OBJECT DriverObject, _In_ PUNICODE_STRING RegistryPath)
{
    WDF_DRIVER_CONFIG config;
    WDF_DRIVER_CONFIG_INIT(&config, EvtDeviceAdd);
    return WdfDriverCreate(DriverObject, RegistryPath, WDF_NO_OBJECT_ATTRIBUTES, &config, WDF_NO_HANDLE);
}

NTSTATUS EvtDeviceAdd(_In_ WDFDRIVER Driver, _Inout_ PWDFDEVICE_INIT DeviceInit)
{
    UNREFERENCED_PARAMETER(Driver);

    // vhf.sys is the function driver; this one filters above it.
    WdfFdoInitSetFilter(DeviceInit);

    // Programs' handles end here rather than at VHF below.
    WDF_FILEOBJECT_CONFIG files;
    WDF_FILEOBJECT_CONFIG_INIT(&files, EvtFileCreate, WDF_NO_EVENT_CALLBACK, WDF_NO_EVENT_CALLBACK);
    files.AutoForwardCleanupClose = WdfFalse;
    WdfDeviceInitSetFileObjectConfig(DeviceInit, &files, WDF_NO_OBJECT_ATTRIBUTES);

    WDF_PNPPOWER_EVENT_CALLBACKS pnp;
    WDF_PNPPOWER_EVENT_CALLBACKS_INIT(&pnp);
    pnp.EvtDevicePrepareHardware = EvtPrepareHardware;
    pnp.EvtDeviceReleaseHardware = EvtReleaseHardware;
    WdfDeviceInitSetPnpPowerEventCallbacks(DeviceInit, &pnp);

    WDF_OBJECT_ATTRIBUTES attributes;
    WDF_OBJECT_ATTRIBUTES_INIT_CONTEXT_TYPE(&attributes, DEVICE_CONTEXT);
    WDFDEVICE device;
    NTSTATUS status = WdfDeviceCreate(&DeviceInit, &attributes, &device);
    if (!NT_SUCCESS(status)) {
        return status;
    }

    // One request at a time, so reports reach VHF in the order written.
    WDF_IO_QUEUE_CONFIG queue;
    WDF_IO_QUEUE_CONFIG_INIT_DEFAULT_QUEUE(&queue, WdfIoQueueDispatchSequential);
    queue.PowerManaged = WdfFalse;
    queue.EvtIoDeviceControl = EvtIoDeviceControl;
    status = WdfIoQueueCreate(device, &queue, WDF_NO_OBJECT_ATTRIBUTES, WDF_NO_HANDLE);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    return WdfDeviceCreateDeviceInterface(device, &GUID_DEVINTERFACE_NSGO_REMOTE_HID, NULL);
}

NTSTATUS EvtPrepareHardware(_In_ WDFDEVICE Device, _In_ WDFCMRESLIST Raw, _In_ WDFCMRESLIST Translated)
{
    UNREFERENCED_PARAMETER(Raw);
    UNREFERENCED_PARAMETER(Translated);

    PDEVICE_CONTEXT context = GetDeviceContext(Device);
    NTSTATUS status = WdfIoTargetCreate(Device, WDF_NO_OBJECT_ATTRIBUTES, &context->Lower);
    if (!NT_SUCCESS(status)) {
        context->Lower = NULL;
        return status;
    }
    // A file of no name opens the device's own stack, where vhf.sys is.
    WDF_IO_TARGET_OPEN_PARAMS open;
    WDF_IO_TARGET_OPEN_PARAMS_INIT_OPEN_BY_FILE(&open, NULL);
    status = WdfIoTargetOpen(context->Lower, &open);
    if (!NT_SUCCESS(status)) {
        EvtReleaseHardware(Device, Translated);
        return status;
    }

    VHF_CONFIG config;
    VHF_CONFIG_INIT(&config,
        WdfIoTargetWdmGetTargetFileHandle(context->Lower),
        sizeof(ReportDescriptor),
        (PUCHAR)ReportDescriptor);
    status = VhfCreate(&config, &context->Vhf);
    if (!NT_SUCCESS(status)) {
        context->Vhf = NULL;
        EvtReleaseHardware(Device, Translated);
        return status;
    }
    status = VhfStart(context->Vhf);
    if (!NT_SUCCESS(status)) {
        EvtReleaseHardware(Device, Translated);
    }
    return status;
}

NTSTATUS EvtReleaseHardware(_In_ WDFDEVICE Device, _In_ WDFCMRESLIST Translated)
{
    UNREFERENCED_PARAMETER(Translated);

    PDEVICE_CONTEXT context = GetDeviceContext(Device);
    if (context->Vhf != NULL) {
        VhfDelete(context->Vhf, TRUE);
        context->Vhf = NULL;
    }
    if (context->Lower != NULL) {
        WdfIoTargetClose(context->Lower);
        WdfObjectDelete(context->Lower);
        context->Lower = NULL;
    }
    return STATUS_SUCCESS;
}

VOID EvtFileCreate(_In_ WDFDEVICE Device, _In_ WDFREQUEST Request, _In_ WDFFILEOBJECT FileObject)
{
    UNREFERENCED_PARAMETER(Device);
    UNREFERENCED_PARAMETER(FileObject);
    WdfRequestComplete(Request, STATUS_SUCCESS);
}

// reportSize returns the size of the report with id, or 0 for none.
static size_t reportSize(UCHAR id)
{
    switch (id) {
    case NSGO_HID_REPORT_KEYBOARD:
        return NSGO_HID_KEYBOARD_SIZE;
    case NSGO_HID_REPORT_ABSOLUTE:
    case NSGO_HID_REPORT_RELATIVE:
        return NSGO_HID_POINTER_SIZE;
    default:
        return 0;
    }
}

static NTSTATUS submit(_In_ VHFHANDLE vhf, _In_reads_bytes_(length) PUCHAR reports, _In_ size_t length)
{
    for (size_t at = 0; at < length;) {
        size_t size = reportSize(reports[at]);
        if (size == 0 || size > length - at) {
            return STATUS_INVALID_PARAMETER;
        }
        at += size;
    }
    for (size_t at = 0; at < length;) {
        HID_XFER_PACKET packet;
        packet.reportId = reports[at];
        packet.reportBuffer = reports + at;
        packet.reportBufferLen = (ULONG)reportSize(reports[at]);
        NTSTATUS status = VhfReadReportSubmit(vhf, &packet);
        if (!NT_SUCCESS(status)) {
            return status;
        }
        at += packet.reportBufferLen;
    }
    return STATUS_SUCCESS;
}

VOID EvtIoDeviceControl(_In_ WDFQUEUE Queue, _In_ WDFREQUEST Request, _In_ size_t OutputBufferLength,
    _In_ size_t InputBufferLength, _In_ ULONG IoControlCode)
{
    UNREFERENCED_PARAMETER(OutputBufferLength);

    PDEVICE_CONTEXT context = GetDeviceContext(WdfIoQueueGetDevice(Queue));
    NTSTATUS status;
    ULONG_PTR information = 0;
    switch (IoControlCode) {
    case IOCTL_NSGO_HID_VERSION: {
        PULONG version;
        status = WdfRequestRetrieveOutputBuffer(Request, sizeof(ULONG), (PVOID *)&version, NULL);
        if (NT_SUCCESS(status)) {
            *version = NSGO_HID_INTERFACE_VERSION;
            information = sizeof(ULONG);
        }
        break;
    }
    case IOCTL_NSGO_HID_SUBMIT: {
        PUCHAR reports;
        size_t length;
        if (context->Vhf == NULL) {
            status = STATUS_DEVICE_NOT_READY;
            break;
        }
        status = WdfRequestRetrieveInputBuffer(Request, 1, (PVOID *)&reports, &length);
        if (NT_SUCCESS(status)) {
            status = submit(context->Vhf, reports, min(length, InputBufferLength));
        }
        break;
    }
    default:
        status = STATUS_INVALID_DEVICE_REQUEST;
        break;
    }
    WdfRequestCompleteWithInformation(Request, status, information);
}
