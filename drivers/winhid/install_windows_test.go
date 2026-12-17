//go:build windows && amd64

package winhid

import (
	"os"
	"path/filepath"
	"testing"
)

// TestVerifyCatalog checks that the unsigned catalog lists the driver and
// INF as built, and refuses a changed driver.
func TestVerifyCatalog(t *testing.T) {
	dir := t.TempDir()
	if err := stage(dir); err != nil {
		t.Fatal(err)
	}
	cat, dll, inf := filepath.Join(dir, "nsgoremotehid.cat"), filepath.Join(dir, "nsgoremotehid.dll"), filepath.Join(dir, infName)
	if err := verifyCatalog(cat, dll, inf); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dll)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 0xff
	if err := os.WriteFile(dll, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyCatalog(cat, dll, inf); err == nil {
		t.Error("a changed driver passed the catalog")
	}
}
