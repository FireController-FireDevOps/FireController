package clientupdate

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestRunningHelperIdentityRequiresKernelProof(t *testing.T) {
	identity, err := runningHelperIdentity("darwin", func(string) (os.FileInfo, error) {
		t.Fatal("Darwin path fallback must not claim running identity")
		return nil, nil
	})
	if identity != nil || err == nil || !strings.Contains(err.Error(), "darwin") {
		t.Fatalf("unexpected Darwin identity result %v %v", identity, err)
	}
	identity, err = runningHelperIdentity("linux", func(path string) (os.FileInfo, error) {
		if path != "/proc/self/exe" {
			t.Fatal("unexpected proof path", path)
		}
		return nil, os.ErrNotExist
	})
	if identity != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing kernel proof passed: %v %v", identity, err)
	}
	if runtime.GOOS == "linux" {
		actual, err := os.Stat("/proc/self/exe")
		if err != nil {
			t.Skip("procfs unavailable on this Linux test host")
		}
		proof, err := RunningHelperIdentity()
		if err != nil || proof == nil || !os.SameFile(actual, proof) {
			t.Fatalf("Linux actual running inode not retained: %v %v", proof, err)
		}
	}
}
