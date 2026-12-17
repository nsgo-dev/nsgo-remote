//go:build windows && amd64

package winhid

import (
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var (
	wintrust                = syscall.NewLazyDLL("wintrust.dll")
	catAdminAcquireContext2 = wintrust.NewProc("CryptCATAdminAcquireContext2")
	catAdminReleaseContext  = wintrust.NewProc("CryptCATAdminReleaseContext")
	catAdminCalcHash2       = wintrust.NewProc("CryptCATAdminCalcHashFromFileHandle2")
	catOpen                 = wintrust.NewProc("CryptCATOpen")
	catClose                = wintrust.NewProc("CryptCATClose")
	catGetMemberInfo        = wintrust.NewProc("CryptCATGetMemberInfo")
)

const cryptcatOpenExisting = 0x2

// verifyCatalog checks that the catalog lists each file's hash as it is,
// so the package signed is the package built.
func verifyCatalog(catalog string, paths ...string) error {
	name, _ := syscall.UTF16PtrFromString(catalog)
	cat, _, e := catOpen.Call(uintptr(unsafe.Pointer(name)), cryptcatOpenExisting, 0, 0, 0)
	if cat == invalidHandleValue || cat == 0 {
		return fmt.Errorf("winhid: open the catalog: %w", e)
	}
	defer catClose.Call(cat)
	for _, p := range paths {
		found := false
		for _, alg := range []string{"SHA256", "SHA1"} {
			tag, err := authenticodeHash(p, alg)
			if err != nil {
				return err
			}
			t, _ := syscall.UTF16PtrFromString(tag)
			if m, _, _ := catGetMemberInfo.Call(cat, uintptr(unsafe.Pointer(t))); m != 0 {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("winhid: the catalog does not list %s as it is", filepath.Base(p))
		}
	}
	return nil
}

// authenticodeHash returns the file's hash as catalogs tag their members,
// in upper-case hex.
func authenticodeHash(path, alg string) (string, error) {
	var admin uintptr
	a, _ := syscall.UTF16PtrFromString(alg)
	if r, _, e := catAdminAcquireContext2.Call(uintptr(unsafe.Pointer(&admin)), 0, uintptr(unsafe.Pointer(a)), 0, 0); r == 0 {
		return "", fmt.Errorf("winhid: hash %s: %w", filepath.Base(path), e)
	}
	defer catAdminReleaseContext.Call(admin, 0)
	p, _ := syscall.UTF16PtrFromString(path)
	f, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return "", err
	}
	defer syscall.CloseHandle(f)
	var hash [64]byte
	n := uint32(len(hash))
	if r, _, e := catAdminCalcHash2.Call(admin, uintptr(f), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&hash[0])), 0); r == 0 {
		return "", fmt.Errorf("winhid: hash %s: %w", filepath.Base(path), e)
	}
	return strings.ToUpper(hex.EncodeToString(hash[:n])), nil
}
