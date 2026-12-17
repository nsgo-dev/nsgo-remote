package display

import (
	"fmt"
	"math"
	"syscall"
	"unsafe"

	"github.com/oneo-me/nsgo-remote/internal/windows"
)

var (
	enumDisplayDevices    = windows.User32.NewProc("EnumDisplayDevicesW")
	enumDisplaySettingsEx = windows.User32.NewProc("EnumDisplaySettingsExW")
	changeDisplaySettings = windows.User32.NewProc("ChangeDisplaySettingsExW")
	monitorFromPoint      = windows.User32.NewProc("MonitorFromPoint")
	getDpiForMonitor      = windows.Shcore.NewProc("GetDpiForMonitor")
)

// WinUser.h's and wingdi.h's values.
const (
	attachedToDesktop, primaryDevice = 0x1, 0x4
	getDeviceInterfaceName           = 0x1 // EDD_GET_DEVICE_INTERFACE_NAME
	currentSettings                  = ^uint32(0)
	interlaced                       = 0x2
	defaultToNearest                 = 0x2
	effectiveDPI                     = 0

	fieldBitsPerPel, fieldWidth, fieldHeight, fieldFrequency = 0x40000, 0x80000, 0x100000, 0x400000
)

// displayDevice is DISPLAY_DEVICEW.
type displayDevice struct {
	cb         uint32
	name       [32]uint16
	str        [128]uint16
	stateFlags uint32
	id         [128]uint16
	key        [128]uint16
}

// devMode is DEVMODEW as a display's, its union holding the position.
type devMode struct {
	deviceName                        [32]uint16
	specVersion, driverVersion        uint16
	size, driverExtra                 uint16
	fields                            uint32
	x, y                              int32
	orientation, fixedOutput          uint32
	color, duplex, yResolution, ttOpt int16
	collate                           int16
	formName                          [32]uint16
	logPixels                         uint16
	bitsPerPel, width, height         uint32
	displayFlags, frequency           uint32
	icmMethod, icmIntent, mediaType   uint32
	ditherType, reserved1, reserved2  uint32
	panningWidth, panningHeight       uint32
}

// winDisplays sets modes through ChangeDisplaySettingsEx without writing
// the registry, so a mode it sets lasts until the journal or a reboot
// restores the registry's. Displays are named by their monitors' device
// interfaces, which outlive the adapter names Windows hands out as they
// connect.
//
// Windows' modes have no scale: its own setting per monitor picks the scale
// of each resolution, and setting a scale writes the registry, so the server
// scales the client's requested physical size by winScale/clientScale to match
// logical UI size against the monitor's existing DPI.
type winDisplays struct{}

// New returns the backend of this system's displays.
func New() (Backend, error) {
	if err := windows.Load(); err != nil {
		return nil, err
	}
	for _, p := range []*syscall.LazyProc{enumDisplayDevices, enumDisplaySettingsEx, changeDisplaySettings, monitorFromPoint, getDpiForMonitor} {
		if err := p.Find(); err != nil {
			return nil, err
		}
	}
	return winDisplays{}, nil
}

// adapter is a display attached to the desktop.
type adapter struct {
	name    *uint16
	device  string // its GDI name, as \\.\DISPLAY1
	id      string
	monitor string // its monitor's description
	primary bool
}

func adapters() []adapter {
	var list []adapter
	for i := uint32(0); ; i++ {
		dd := displayDevice{cb: uint32(unsafe.Sizeof(displayDevice{}))}
		if r, _, _ := enumDisplayDevices.Call(0, uintptr(i), uintptr(unsafe.Pointer(&dd)), 0); r == 0 {
			return list
		}
		if dd.stateFlags&attachedToDesktop == 0 {
			continue
		}
		device := syscall.UTF16ToString(dd.name[:])
		a := adapter{name: &dd.name[0], device: device, id: device, primary: dd.stateFlags&primaryDevice != 0}
		mon := displayDevice{cb: uint32(unsafe.Sizeof(displayDevice{}))}
		if r, _, _ := enumDisplayDevices.Call(uintptr(unsafe.Pointer(a.name)), 0, uintptr(unsafe.Pointer(&mon)), getDeviceInterfaceName); r != 0 {
			if id := syscall.UTF16ToString(mon.id[:]); id != "" {
				a.id = id
			}
			a.monitor = syscall.UTF16ToString(mon.str[:])
		}
		list = append(list, a)
	}
}

func (a adapter) current() (devMode, bool) {
	dm := devMode{size: uint16(unsafe.Sizeof(devMode{}))}
	r, _, _ := enumDisplaySettingsEx.Call(uintptr(unsafe.Pointer(a.name)), uintptr(currentSettings), uintptr(unsafe.Pointer(&dm)), 0)
	return dm, r != 0
}

// modes returns the adapter's progressive modes at its current color depth
// and orientation, one of each size and refresh rate.
func (a adapter) modes(cur devMode) ([]Mode, []devMode) {
	var modes []Mode
	var dms []devMode
	seen := map[Mode]bool{}
	for i := uint32(0); ; i++ {
		dm := devMode{size: uint16(unsafe.Sizeof(devMode{}))}
		if r, _, _ := enumDisplaySettingsEx.Call(uintptr(unsafe.Pointer(a.name)), uintptr(i), uintptr(unsafe.Pointer(&dm)), 0); r == 0 {
			return modes, dms
		}
		m := modeOf(dm)
		if dm.bitsPerPel != cur.bitsPerPel || dm.displayFlags&interlaced != 0 || seen[m] {
			continue
		}
		seen[m] = true
		modes, dms = append(modes, m), append(dms, dm)
	}
}

func modeOf(dm devMode) Mode {
	return Mode{Width: int(dm.width), Height: int(dm.height), Refresh: float64(dm.frequency)}
}

// scale returns the scale Windows gives the monitor at the mode's position.
func scale(dm devMode) float64 {
	pt := uintptr(uint32(dm.x)) | uintptr(uint32(dm.y))<<32
	mon, _, _ := monitorFromPoint.Call(pt, defaultToNearest)
	var x, y uint32
	if r, _, _ := getDpiForMonitor.Call(mon, effectiveDPI, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y))); r != 0 || x == 0 {
		return 1
	}
	return math.Round(float64(x)/96*100) / 100
}

func (winDisplays) Modes() (map[string]Mode, error) {
	modes := map[string]Mode{}
	for _, a := range adapters() {
		dm, ok := a.current()
		if !ok {
			continue
		}
		m := modeOf(dm)
		m.Scale = scale(dm)
		modes[a.id] = m
	}
	return modes, nil
}

// List returns the displays attached to the desktop, the primary one
// first, with their bounds in the desktop's physical pixels.
func List() ([]Info, error) {
	if err := windows.Load(); err != nil {
		return nil, err
	}
	var list []Info
	for n, a := range adapters() {
		dm, ok := a.current()
		if !ok || dm.width == 0 || dm.height == 0 {
			continue
		}
		name := a.monitor
		if name == "" {
			name = fmt.Sprintf("Display %d", n+1)
		}
		d := Info{
			ID: a.id, Name: name, Primary: a.primary, Device: a.device,
			Bounds: Rect{float64(dm.x), float64(dm.y), float64(dm.width), float64(dm.height)},
			Width:  int(dm.width), Height: int(dm.height), Scale: scale(dm),
		}
		if d.Primary {
			list = append([]Info{d}, list...)
		} else {
			list = append(list, d)
		}
	}
	return list, nil
}

// Follow sets display id's mode, the primary display's for "".
func (winDisplays) Follow(id string, width, height int, clientScale float64) error {
	for _, a := range adapters() {
		if id == "" && !a.primary || id != "" && a.id != id {
			continue
		}
		cur, ok := a.current()
		if !ok {
			return fmt.Errorf("display: %s has no mode", a.id)
		}
		targetW, targetH := scaledTarget(width, height, clientScale, scale(cur))
		modes, dms := a.modes(cur)
		i := Closest(modes, modeOf(cur), targetW, targetH, 0)
		if i < 0 || modes[i] == modeOf(cur) {
			return nil
		}
		return set(a, dms[i])
	}
	return fmt.Errorf("display: no display %q", id)
}

// scaledTarget adjusts a client's requested physical pixel size (at
// clientScale) to the resolution that preserves logical UI size on a Windows
// monitor whose own DPI scale is winScale.
func scaledTarget(width, height int, clientScale, winScale float64) (int, int) {
	if width <= 0 || height <= 0 || clientScale <= 0 || winScale <= 0 {
		return width, height
	}
	targetW := max(1, int(math.Round(float64(width)*winScale/clientScale)))
	targetH := max(1, int(math.Round(float64(height)*winScale/clientScale)))
	return targetW, targetH
}

// Set sets display id's size and refresh rate, leaving its scale to
// Windows, which gives it back with the size.
func (winDisplays) Set(id string, mode Mode) error {
	for _, a := range adapters() {
		if a.id != id {
			continue
		}
		cur, ok := a.current()
		if !ok {
			return fmt.Errorf("display: %s has no mode", id)
		}
		want := Mode{Width: mode.Width, Height: mode.Height, Refresh: math.Round(mode.Refresh)}
		if modeOf(cur) == want {
			return nil
		}
		modes, dms := a.modes(cur)
		for i, m := range modes {
			if m == want {
				return set(a, dms[i])
			}
		}
		return fmt.Errorf("display: %s has no mode %+v", id, mode)
	}
	return fmt.Errorf("display: no display %s", id)
}

// set sets the adapter's mode for this boot, without CDS_UPDATEREGISTRY.
func set(a adapter, dm devMode) error {
	dm.fields = fieldBitsPerPel | fieldWidth | fieldHeight | fieldFrequency
	r, _, _ := changeDisplaySettings.Call(uintptr(unsafe.Pointer(a.name)), uintptr(unsafe.Pointer(&dm)), 0, 0, 0)
	if e := int32(r); e != 0 { // DISP_CHANGE_SUCCESSFUL
		return fmt.Errorf("display: ChangeDisplaySettingsEx of %s failed with %d", a.id, e)
	}
	return nil
}
