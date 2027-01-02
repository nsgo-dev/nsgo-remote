package server_test

import (
	"os"
	"os/exec"
	"testing"
)

// TestAndroidBuild cross-compiles the package for Android without cgo, where
// a dependency on purego, as NSGo Media's codecs have, does not build.
func TestAndroidBuild(t *testing.T) {
	if _, err := os.Stat("../go.mod"); err != nil {
		t.Skip("the module's source is not here")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	// The host builds none of the Android files, so read the folder to have
	// go test run this again, not take a cached result, once one changes.
	if _, err := os.ReadDir("."); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", ".")
	cmd.Env = append(cmd.Environ(), "GOOS=android", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build for android/arm64 without cgo: %v\n%s", err, out)
	}
}
