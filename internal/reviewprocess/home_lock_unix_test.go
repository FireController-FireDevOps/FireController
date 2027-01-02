//go:build linux || darwin

package reviewprocess

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSharedLoginLeaseHeldAcrossProcesses(t *testing.T) {
	if path := os.Getenv("TEST_SHARED_LOGIN_LEASE_PATH"); path != "" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		fmt.Println("lease held")
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}
	f := newProcessFixture(t)
	shared := filepath.Join(f.dir, "shared-home")
	const fixtureName = ".coderabbit/machine-id"
	target := filepath.Join(shared, fixtureName)
	if err := writeAtomic(target, []byte("original")); err != nil {
		t.Fatal(err)
	}
	r, err := New(f.manager, f.executable(t, "exit 0"), map[string]string{"HOME": shared}, WithIsolatedHomes(filepath.Join(f.dir, "homes")))
	if err != nil {
		t.Fatal(err)
	}
	prepare := func() func(bool, bool) {
		env, release, err := r.prepareHome()
		if err != nil {
			t.Fatal(err)
		}
		var once sync.Once
		finish := func(clean, removable bool) {
			once.Do(func() { release(clean, removable) })
		}
		t.Cleanup(func() { finish(false, true) })
		for _, e := range env {
			if home, ok := strings.CutPrefix(e, "HOME="); ok {
				if err := writeAtomic(filepath.Join(home, fixtureName), []byte("candidate")); err != nil {
					t.Fatal(err)
				}
				return finish
			}
		}
		t.Fatal("isolated HOME missing")
		return nil
	}
	release := prepare()
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSharedLoginLeaseHeldAcrossProcesses$")
	child.Env = append(os.Environ(), "TEST_SHARED_LOGIN_LEASE_PATH="+filepath.Join(shared, ".firecontroller-review-login.lock"))
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "lease held\n" {
		t.Fatalf("fixture subprocess did not hold its lease: %q %v", line, err)
	}
	release(true, true)
	if data, err := os.ReadFile(target); err != nil || string(data) != "original" {
		t.Fatalf("writeback did not honor other process custody: %q %v", data, err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	prepare()(true, true)
	if data, err := os.ReadFile(target); err != nil || string(data) != "candidate" {
		t.Fatalf("released lease still blocked independent writeback: %q %v", data, err)
	}
}

func TestSharedLoginLeaseRejectsLinkedLock(t *testing.T) {
	home := t.TempDir()
	other := filepath.Join(t.TempDir(), "untouched")
	if err := os.WriteFile(other, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, sharedLoginLeaseName)
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	if release, err := acquireSharedLoginLease(home); err == nil {
		release()
		t.Fatal("linked lease was accepted")
	}
	if target, err := os.Readlink(link); err != nil || target != other {
		t.Fatalf("operator link changed: %q %v", target, err)
	}
	if data, err := os.ReadFile(other); err != nil || string(data) != "fixture" {
		t.Fatalf("link target changed: %q %v", data, err)
	}
}

func TestPrivateHomeDirectoryKeepsOwnerAccess(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := makeOwnedHomeDirectoryPrivate(dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatal(info, err)
	}
}

func TestHomeDirectoryCreationKeepsExistingMode(t *testing.T) {
	parent := t.TempDir()
	existing := filepath.Join(parent, "existing")
	if err := os.Mkdir(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(existing, 0o750); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(existing, "new", "leaf")
	if err := ensureHomeDirectories(child); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		mode os.FileMode
	}{
		{existing, 0o750},
		{filepath.Dir(child), 0o700},
		{child, 0o700},
	} {
		if info, err := os.Stat(tc.path); err != nil || info.Mode().Perm() != tc.mode {
			t.Fatal(tc.path, info, err)
		}
	}
}

func TestPrivateHomeRefusesRegularFileWithoutChangingMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ordinary-file")
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := makeOwnedHomeDirectoryPrivate(path); err == nil {
		t.Fatal("a regular file was accepted as a private home directory")
	}
	if after, err := os.Stat(path); err != nil || after.Mode() != before.Mode() {
		t.Fatal(after, err)
	}
}

func TestNewSharedLoginLeaseHasPrivateUsableMode(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, sharedLoginLeaseName)
	release, err := acquireSharedLoginLease(home)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	release()
	if err != nil || before.Mode().Perm() != 0o600 {
		t.Fatal(before, err)
	}
	release, err = acquireSharedLoginLease(home)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) || after.Mode().Perm() != 0o600 {
		t.Fatal(after, err)
	}
}

func TestCompletedRunRemovesReadOnlyHomeDirectories(t *testing.T) {
	root, shared := t.TempDir(), t.TempDir()
	r := Runner{homeRoot: root, home: shared}
	_, release, err := r.prepareHome()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatal("missing run home", err)
	}
	dir := filepath.Join(root, entries[0].Name(), ".coderabbit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stats"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	release(false, true)
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Error("completed home was retained", err)
	}
	if info, err := os.Stat(shared); err != nil || info.Mode().Perm() != 0o750 {
		t.Error("shared directory changed", err)
	}
}
