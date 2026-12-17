package inject

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

var (
	cfgmgr32                   = syscall.NewLazyDLL("cfgmgr32.dll")
	cmGetInterfaceListSize     = cfgmgr32.NewProc("CM_Get_Device_Interface_List_SizeW")
	cmGetInterfaceList         = cfgmgr32.NewProc("CM_Get_Device_Interface_ListW")
	errHIDDriverMissing        = errors.New("inject: NSGo Remote's HID driver is not installed")
	errHIDDriverVersionUnknown = errors.New("inject: NSGo Remote's HID driver speaks another interface version")
)

// hidInterface is GUID_DEVINTERFACE_NSGO_REMOTE_HID, the driver's device
// interface, which only SYSTEM and Administrators may open.
var hidInterface = syscall.GUID{
	Data1: 0xa9f5168b, Data2: 0x4945, Data3: 0x45f6,
	Data4: [8]byte{0x99, 0x39, 0x2b, 0xe5, 0xc4, 0xb3, 0x76, 0xf6},
}

const (
	hidInterfaceVersion = 1

	// The driver's IOCTLs: CTL_CODE(FILE_DEVICE_UNKNOWN, 0x800 and 0x801,
	// METHOD_BUFFERED, FILE_READ_ACCESS and FILE_WRITE_ACCESS).
	ioctlHIDVersion = 0x226000
	ioctlHIDSubmit  = 0x22a004

	crSuccess          = 0
	crBufferSmall      = 0x1a
	errorFileNotFound  = syscall.Errno(2)
	errorDevNotExist   = syscall.Errno(55)
	errorBadCommand    = syscall.Errno(22)
	errorNotReady      = syscall.Errno(21)
	errorGenFailure    = syscall.Errno(31)
	errorInvalidHandle = syscall.Errno(6)
)

// hidDevice writes reports to the driver's device, opening it again when a
// reinstall or restart of the driver closed the handle.
type hidDevice struct {
	mu     sync.Mutex
	handle syscall.Handle
}

// openHIDDevice opens the driver's device and checks it speaks this
// interface version.
func openHIDDevice() (*hidDevice, error) {
	h, err := openHIDHandle()
	if err != nil {
		return nil, err
	}
	return &hidDevice{handle: h}, nil
}

func openHIDHandle() (syscall.Handle, error) {
	paths, err := hidInterfacePaths()
	if err != nil {
		return syscall.InvalidHandle, err
	}
	if len(paths) == 0 {
		return syscall.InvalidHandle, errHIDDriverMissing
	}
	var last error
	for _, p := range paths {
		name, err := syscall.UTF16PtrFromString(p)
		if err != nil {
			continue
		}
		h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE,
			syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
		if err != nil {
			last = fmt.Errorf("inject: open NSGo Remote's HID driver: %w", err)
			continue
		}
		var version, n uint32
		err = syscall.DeviceIoControl(h, ioctlHIDVersion, nil, 0, (*byte)(unsafe.Pointer(&version)), 4, &n, nil)
		if err == nil && n == 4 && version == hidInterfaceVersion {
			return h, nil
		}
		syscall.CloseHandle(h)
		last = errHIDDriverVersionUnknown
	}
	return syscall.InvalidHandle, last
}

// hidInterfacePaths lists the paths of the driver's present devices.
func hidInterfacePaths() ([]string, error) {
	if err := cfgmgr32.Load(); err != nil {
		return nil, err
	}
	for range 4 {
		var size uint32
		if r, _, _ := cmGetInterfaceListSize.Call(uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&hidInterface)), 0, 0); r != crSuccess {
			return nil, fmt.Errorf("inject: CM_Get_Device_Interface_List_Size: CONFIGRET %#x", r)
		}
		if size <= 1 {
			return nil, nil
		}
		buf := make([]uint16, size)
		r, _, _ := cmGetInterfaceList.Call(uintptr(unsafe.Pointer(&hidInterface)), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(size), 0)
		if r == crBufferSmall {
			continue // a device arrived between the calls
		}
		if r != crSuccess {
			return nil, fmt.Errorf("inject: CM_Get_Device_Interface_List: CONFIGRET %#x", r)
		}
		var paths []string
		for start := 0; start < len(buf) && buf[start] != 0; {
			end := start
			for end < len(buf) && buf[end] != 0 {
				end++
			}
			paths = append(paths, syscall.UTF16ToString(buf[start:end]))
			start = end + 1
		}
		return paths, nil
	}
	return nil, errors.New("inject: the HID driver's device list kept changing")
}

// submit hands reports, back to back, to the driver, opening its device
// again once if the handle went stale.
func (d *hidDevice) submit(reports []byte) error {
	if len(reports) == 0 {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	err := d.ioctl(reports)
	if err == nil || !stale(err) {
		return err
	}
	if d.handle != syscall.InvalidHandle {
		syscall.CloseHandle(d.handle)
	}
	d.handle, err = openHIDHandle()
	if err != nil {
		return err
	}
	return d.ioctl(reports)
}

func (d *hidDevice) ioctl(reports []byte) error {
	if d.handle == syscall.InvalidHandle {
		return errorInvalidHandle
	}
	var n uint32
	return syscall.DeviceIoControl(d.handle, ioctlHIDSubmit, &reports[0], uint32(len(reports)), nil, 0, &n, nil)
}

// stale reports an error of a handle whose device went away.
func stale(err error) bool {
	switch err {
	case errorInvalidHandle, errorDevNotExist, errorBadCommand, errorNotReady, errorGenFailure, errorFileNotFound:
		return true
	}
	return false
}

func (d *hidDevice) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.handle != syscall.InvalidHandle {
		syscall.CloseHandle(d.handle)
		d.handle = syscall.InvalidHandle
	}
}
