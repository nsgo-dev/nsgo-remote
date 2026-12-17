//go:build windows && amd64

package winhid

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

//go:embed amd64 sign.ps1 signer.ps1 untrust.ps1
var files embed.FS

const infName = "nsgoremotehid.inf"

var (
	setupapi                  = syscall.NewLazyDLL("setupapi.dll")
	newdev                    = syscall.NewLazyDLL("newdev.dll")
	cfgmgr32                  = syscall.NewLazyDLL("cfgmgr32.dll")
	getClassDevs              = setupapi.NewProc("SetupDiGetClassDevsW")
	enumDeviceInfo            = setupapi.NewProc("SetupDiEnumDeviceInfo")
	getDeviceRegistryProperty = setupapi.NewProc("SetupDiGetDeviceRegistryPropertyW")
	setDeviceRegistryProperty = setupapi.NewProc("SetupDiSetDeviceRegistryPropertyW")
	createDeviceInfoList      = setupapi.NewProc("SetupDiCreateDeviceInfoList")
	createDeviceInfo          = setupapi.NewProc("SetupDiCreateDeviceInfoW")
	callClassInstaller        = setupapi.NewProc("SetupDiCallClassInstaller")
	destroyDeviceInfoList     = setupapi.NewProc("SetupDiDestroyDeviceInfoList")
	openDevRegKey             = setupapi.NewProc("SetupDiOpenDevRegKey")
	uninstallOEMInf           = setupapi.NewProc("SetupUninstallOEMInfW")
	getInfDriverStoreLocation = setupapi.NewProc("SetupGetInfDriverStoreLocationW")
	updateDriverForDevices    = newdev.NewProc("UpdateDriverForPlugAndPlayDevicesW")
	diUninstallDevice         = newdev.NewProc("DiUninstallDevice")
	getDevNodeStatus          = cfgmgr32.NewProc("CM_Get_DevNode_Status")

	// systemClass is GUID_DEVCLASS_SYSTEM, the INF's class.
	systemClass = syscall.GUID{Data1: 0x4d36e97d, Data2: 0xe325, Data3: 0x11ce,
		Data4: [8]byte{0xbf, 0xc1, 0x08, 0x00, 0x2b, 0xe1, 0x03, 0x18}}
)

const (
	digcfAllClasses    = 0x4
	spdrpHardwareID    = 0x1
	dicdGenerateID     = 0x1
	difRegisterDevice  = 0x19
	installFlagForce   = 0x1
	suoiForceDelete    = 0x1
	dicsFlagGlobal     = 0x1
	diregDrv           = 0x2
	dnStarted          = 0x8
	crSuccess          = 0
	invalidHandleValue = ^uintptr(0)
	tokenElevation     = 20
)

// devInfoData is SP_DEVINFO_DATA.
type devInfoData struct {
	size     uint32
	class    syscall.GUID
	devInst  uint32
	reserved uintptr
}

// Install installs the driver, or updates it to this package's, and
// starts its device. It signs the package's catalog with a certificate
// made for this machine, trusts only that certificate's public half, and
// then removes the driver packages and certificates of earlier installs.
// It does nothing when the device already runs this package. It reports
// whether Windows needs a restart to finish.
func Install() (reboot bool, err error) {
	if err := elevated(); err != nil {
		return false, err
	}
	if state, err := Status(); err == nil && state.Started && state.Problem == 0 && runs(state.InfName) {
		return false, nil
	}
	dir, err := os.MkdirTemp("", "nsgoremotehid-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	if err := stage(dir); err != nil {
		return false, err
	}
	if err := verifyCatalog(filepath.Join(dir, "nsgoremotehid.cat"), filepath.Join(dir, "nsgoremotehid.dll"), filepath.Join(dir, infName)); err != nil {
		return false, err
	}
	out, err := powershell(dir, "sign.ps1", "-Catalog", filepath.Join(dir, "nsgoremotehid.cat"), "-Subject", SignerSubject)
	if err != nil {
		return false, err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return false, errors.New("winhid: signing printed no thumbprint")
	}
	thumbprint := fields[len(fields)-1]
	// What fails from here leaves trusted only the signer of the package
	// the device runs.
	fail := func(err error) (bool, error) {
		untrust(dir, activeSigner(dir))
		return false, err
	}
	if err := ensureDevice(); err != nil {
		return fail(err)
	}
	inf, _ := syscall.UTF16PtrFromString(filepath.Join(dir, infName))
	hwid, _ := syscall.UTF16PtrFromString(HardwareID)
	var restart int32
	if r, _, e := updateDriverForDevices.Call(0, uintptr(unsafe.Pointer(hwid)), uintptr(unsafe.Pointer(inf)), installFlagForce, uintptr(unsafe.Pointer(&restart))); r == 0 {
		return fail(fmt.Errorf("winhid: install the driver: %w", e))
	}
	reboot = restart != 0
	state, err := Status()
	if err != nil {
		return fail(err)
	}
	if !runs(state.InfName) {
		// Windows keeps a package of the same version it has; a changed
		// driver needs a higher DriverVer.
		return fail(fmt.Errorf("winhid: the device kept the driver package %s", state.InfName))
	}
	if err := removePackages(state.InfName); err != nil {
		return reboot, err
	}
	if err := untrust(dir, thumbprint); err != nil {
		return reboot, err
	}
	if state.Problem != 0 {
		return reboot, fmt.Errorf("winhid: the driver's device has problem code %d", state.Problem)
	}
	return reboot, nil
}

// untrust removes the certificates installs made but keep's.
func untrust(dir, keep string) error {
	args := []string{"-Subject", SignerSubject}
	if keep != "" {
		args = append(args, "-Keep", keep)
	}
	_, err := powershell(dir, "untrust.ps1", args...)
	return err
}

// storeDir returns the driver store folder of the driver package inf,
// such as oem12.inf.
func storeDir(inf string) string {
	if inf == "" {
		return ""
	}
	name, _ := syscall.UTF16PtrFromString(inf)
	var buf [syscall.MAX_PATH]uint16
	var n uint32
	if r, _, _ := getInfDriverStoreLocation.Call(uintptr(unsafe.Pointer(name)), 0, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&n))); r == 0 {
		return ""
	}
	return filepath.Dir(syscall.UTF16ToString(buf[:]))
}

// runs reports whether the driver package inf holds this package's driver.
func runs(inf string) bool {
	dir := storeDir(inf)
	if dir == "" {
		return false
	}
	have, err := os.ReadFile(filepath.Join(dir, "nsgoremotehid.dll"))
	if err != nil {
		return false
	}
	want, err := files.ReadFile("amd64/nsgoremotehid.dll")
	return err == nil && bytes.Equal(have, want)
}

// activeSigner returns the thumbprint of the certificate that signed the
// package the device runs, or "" for none.
func activeSigner(dir string) string {
	state, err := Status()
	if err != nil {
		return ""
	}
	store := storeDir(state.InfName)
	if store == "" {
		return ""
	}
	out, err := powershell(dir, "signer.ps1", filepath.Join(store, "nsgoremotehid.cat"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// Uninstall removes the driver's devices, its packages in the driver store
// and the certificates installs made. It reports whether Windows needs a
// restart to finish.
func Uninstall() (reboot bool, err error) {
	if err := elevated(); err != nil {
		return false, err
	}
	var errs []error
	err = eachDevice(func(set uintptr, data *devInfoData) error {
		var restart int32
		if r, _, e := diUninstallDevice.Call(0, set, uintptr(unsafe.Pointer(data)), 0, uintptr(unsafe.Pointer(&restart))); r == 0 {
			return fmt.Errorf("winhid: remove the driver's device: %w", e)
		}
		reboot = reboot || restart != 0
		return nil
	})
	errs = append(errs, err, removePackages(""))
	dir, err := os.MkdirTemp("", "nsgoremotehid-")
	if err != nil {
		return reboot, errors.Join(append(errs, err)...)
	}
	defer os.RemoveAll(dir)
	if err := stage(dir); err != nil {
		return reboot, errors.Join(append(errs, err)...)
	}
	err = untrust(dir, "")
	return reboot, errors.Join(append(errs, err)...)
}

// Status returns how the driver's device is.
func Status() (State, error) {
	var state State
	err := eachDevice(func(set uintptr, data *devInfoData) error {
		state.Installed = true
		var status, problem uint32
		if r, _, _ := getDevNodeStatus.Call(uintptr(unsafe.Pointer(&status)), uintptr(unsafe.Pointer(&problem)), uintptr(data.devInst), 0); r == crSuccess {
			state.Problem, state.Started = problem, status&dnStarted != 0
		}
		state.InfName = driverInf(set, data)
		return nil
	})
	return state, err
}

// stage writes the driver package and scripts to dir.
func stage(dir string) error {
	return fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := files.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, filepath.Base(path)), b, 0o600)
	})
}

func powershellPath() string {
	return filepath.Join(systemRoot(), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
}

// systemRoot returns the Windows folder, C:\Windows when the environment
// names none.
func systemRoot() string {
	if root := os.Getenv("SystemRoot"); root != "" {
		return root
	}
	return `C:\Windows`
}

// powershell runs a staged script of dir with args and returns its output.
func powershell(dir, script string, args ...string) (string, error) {
	return run(powershellPath(), append([]string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", filepath.Join(dir, script)}, args...)...)
}

func run(name string, args ...string) (string, error) {
	var out, stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("winhid: %s: %w: %s", filepath.Base(args[len(args)-1]), err, strings.TrimSpace(stderr.String()+out.String()))
	}
	return out.String(), nil
}

// elevated fails unless the process runs as an elevated administrator.
func elevated() error {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return err
	}
	defer token.Close()
	var elevation, n uint32
	if err := syscall.GetTokenInformation(token, tokenElevation, (*byte)(unsafe.Pointer(&elevation)), 4, &n); err != nil {
		return err
	}
	if elevation == 0 {
		return errors.New("winhid: installing the driver needs an elevated administrator")
	}
	return nil
}

// eachDevice calls fn with each root-enumerated device of HardwareID,
// present or not.
func eachDevice(fn func(set uintptr, data *devInfoData) error) error {
	root, _ := syscall.UTF16PtrFromString("ROOT")
	set, _, e := getClassDevs.Call(0, uintptr(unsafe.Pointer(root)), 0, digcfAllClasses)
	if set == invalidHandleValue {
		return fmt.Errorf("winhid: list devices: %w", e)
	}
	defer destroyDeviceInfoList.Call(set)
	for i := uintptr(0); ; i++ {
		data := devInfoData{size: uint32(unsafe.Sizeof(devInfoData{}))}
		if r, _, _ := enumDeviceInfo.Call(set, i, uintptr(unsafe.Pointer(&data))); r == 0 {
			return nil
		}
		if !hasHardwareID(set, &data) {
			continue
		}
		if err := fn(set, &data); err != nil {
			return err
		}
	}
}

func hasHardwareID(set uintptr, data *devInfoData) bool {
	var buf [512]uint16
	var regType, size uint32
	r, _, _ := getDeviceRegistryProperty.Call(set, uintptr(unsafe.Pointer(data)), spdrpHardwareID,
		uintptr(unsafe.Pointer(&regType)), uintptr(unsafe.Pointer(&buf[0])), unsafe.Sizeof(buf), uintptr(unsafe.Pointer(&size)))
	if r == 0 {
		return false
	}
	return multiSZContains(buf[:min(int(size)/2, len(buf))], HardwareID)
}

// multiSZContains reports whether the REG_MULTI_SZ list holds s, in any
// case.
func multiSZContains(list []uint16, s string) bool {
	for start := 0; start < len(list) && list[start] != 0; {
		end := start
		for end < len(list) && list[end] != 0 {
			end++
		}
		if strings.EqualFold(syscall.UTF16ToString(list[start:end]), s) {
			return true
		}
		start = end + 1
	}
	return false
}

// driverInf returns the device's driver package in the driver store.
func driverInf(set uintptr, data *devInfoData) string {
	key, _, _ := openDevRegKey.Call(set, uintptr(unsafe.Pointer(data)), dicsFlagGlobal, 0, diregDrv, syscall.KEY_READ)
	if key == invalidHandleValue || key == 0 {
		return ""
	}
	k := syscall.Handle(key)
	defer syscall.RegCloseKey(k)
	var buf [260]uint16
	n := uint32(unsafe.Sizeof(buf))
	name, _ := syscall.UTF16PtrFromString("InfPath")
	if syscall.RegQueryValueEx(k, name, nil, nil, (*byte)(unsafe.Pointer(&buf[0])), &n) != nil {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}

// ensureDevice makes the root-enumerated device the driver runs on unless
// one exists.
func ensureDevice() error {
	state, err := Status()
	if err != nil || state.Installed {
		return err
	}
	set, _, e := createDeviceInfoList.Call(uintptr(unsafe.Pointer(&systemClass)), 0)
	if set == invalidHandleValue {
		return fmt.Errorf("winhid: make the device: %w", e)
	}
	defer destroyDeviceInfoList.Call(set)
	class, _ := syscall.UTF16PtrFromString("System")
	data := devInfoData{size: uint32(unsafe.Sizeof(devInfoData{}))}
	if r, _, e := createDeviceInfo.Call(set, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(&systemClass)), 0, 0, dicdGenerateID, uintptr(unsafe.Pointer(&data))); r == 0 {
		return fmt.Errorf("winhid: make the device: %w", e)
	}
	ids := utf16.Encode([]rune(HardwareID + "\x00\x00"))
	if r, _, e := setDeviceRegistryProperty.Call(set, uintptr(unsafe.Pointer(&data)), spdrpHardwareID, uintptr(unsafe.Pointer(&ids[0])), uintptr(2*len(ids))); r == 0 {
		return fmt.Errorf("winhid: name the device: %w", e)
	}
	if r, _, e := callClassInstaller.Call(difRegisterDevice, set, uintptr(unsafe.Pointer(&data))); r == 0 {
		return fmt.Errorf("winhid: register the device: %w", e)
	}
	return nil
}

// removePackages uninstalls the driver store's packages of this driver
// but keep.
func removePackages(keep string) error {
	paths, _ := filepath.Glob(filepath.Join(systemRoot(), "INF", "oem*.inf"))
	var errs []error
	for _, p := range paths {
		name := filepath.Base(p)
		if strings.EqualFold(name, keep) || !ours(p) {
			continue
		}
		n, _ := syscall.UTF16PtrFromString(name)
		if r, _, e := uninstallOEMInf.Call(uintptr(unsafe.Pointer(n)), suoiForceDelete, 0); r == 0 {
			errs = append(errs, fmt.Errorf("winhid: remove the driver package %s: %w", name, e))
		}
	}
	return errors.Join(errs...)
}

// ours reports whether the INF at path is this driver's.
func ours(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if len(b) >= 2 && b[0] == 0xff && b[1] == 0xfe {
		u := make([]uint16, (len(b)-2)/2)
		for i := range u {
			u[i] = uint16(b[2+2*i]) | uint16(b[3+2*i])<<8
		}
		b = []byte(string(utf16.Decode(u)))
	}
	return bytes.Contains(bytes.ToLower(b), []byte(strings.ToLower(HardwareID)))
}
