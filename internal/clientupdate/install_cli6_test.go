//go:build linux || darwin

package clientupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pruningFixture(t *testing.T, count int) Installation {
	t.Helper()
	home := t.TempDir()
	i := Installation{Home: home, Root: filepath.Join(home, ".local", "lib", "firecontroller")}
	for n := range count {
		dir := filepath.Join(i.Root, fmt.Sprintf("%040d", n))
		if err := writeFile(filepath.Join(dir, "bin", "fc"), []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(int64(n+1), 0)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := i.selectRelease(fmt.Sprintf("%040d", count-1)); err != nil {
		t.Fatal(err)
	}
	return i
}

func TestPruneRetainsRootlessRevisionTokens(t *testing.T) {
	i := pruningFixture(t, keepReleases+3)
	bin := filepath.Join(i.Home, ".local", "bin")
	first, second, third := fmt.Sprintf("%040d", 0), fmt.Sprintf("%040d", 1), fmt.Sprintf("%040d", 2)
	// The two real revision references have no literal installation root.
	// A longer digest containing the third revision is not a stand-alone SHA.
	launcher := "REV=" + first + "\n" +
		"SECOND=" + second + "\n" +
		"DIGEST=" + third + strings.Repeat("f", 24) + "\n" +
		"exec $FC_ROOT/$REV/bin/fc\n"
	if err := writeFile(filepath.Join(bin, "dynamic"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	if removed, err := i.prune(t.Context()); err != nil || removed != 1 {
		t.Fatal("unexpected prune result", removed, err)
	}
	for _, revision := range []string{first, second} {
		if _, err := os.Stat(filepath.Join(i.Root, revision, "bin", "fc")); err != nil {
			t.Fatal("dynamic revision reference lost", revision, err)
		}
	}
	if _, err := os.Stat(filepath.Join(i.Root, third)); !os.IsNotExist(err) {
		t.Fatal("digest fragment treated as a revision", err)
	}
}

func TestPruneReadsResolvedExternalLauncher(t *testing.T) {
	i := pruningFixture(t, keepReleases+3)
	bin := filepath.Join(i.Home, ".local", "bin")
	outside := t.TempDir()
	pinned := fmt.Sprintf("%040d", 0)
	other := fmt.Sprintf("%040d", 1)
	if err := writeFile(filepath.Join(outside, "launcher"), []byte("REV="+pinned+"\nexec $FC_ROOT/$REV/bin/fc\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "launcher"), filepath.Join(bin, "fc-old")); err != nil {
		t.Fatal(err)
	}
	// A real managed executable exceeds the launcher-read buffer; its resolved
	// path suffices and must not prevent pruning.
	managed := filepath.Join(i.Root, other, "bin", "fc")
	if err := writeFile(managed, []byte(strings.Repeat("x", launcherReadBufferBytes+1)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(managed, filepath.Join(bin, "fc-managed")); err != nil {
		t.Fatal(err)
	}
	if removed, err := i.prune(t.Context()); err != nil || removed != 1 {
		t.Fatal("unexpected prune result", removed, err)
	}
	for _, revision := range []string{pinned, other} {
		if _, err := os.Stat(filepath.Join(i.Root, revision)); err != nil {
			t.Fatal("lost pinned revision", revision, err)
		}
	}
}

func TestPruneDoesNotDeleteOnIncompleteLauncherInspection(t *testing.T) {
	for _, problem := range []string{"unresolved-root", "unresolved-link"} {
		t.Run(problem, func(t *testing.T) {
			i := pruningFixture(t, keepReleases+2)
			bin := filepath.Join(i.Home, ".local", "bin")
			if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
				t.Fatal(err)
			}
			var remove string
			switch problem {
			case "unresolved-root":
				remove = bin
				if err := os.Symlink(filepath.Join(i.Home, "missing"), remove); err != nil {
					t.Fatal(err)
				}
			case "unresolved-link":
				if err := os.MkdirAll(bin, 0o700); err != nil {
					t.Fatal(err)
				}
				remove = filepath.Join(bin, "alias")
				if err := os.Symlink(filepath.Join(i.Home, "missing"), remove); err != nil {
					t.Fatal(err)
				}
			}
			if removed, err := i.prune(t.Context()); err == nil || removed != 0 {
				t.Fatal("pruned without complete launcher inspection", removed, err)
			}
			for n := range keepReleases + 2 {
				if _, err := os.Stat(filepath.Join(i.Root, fmt.Sprintf("%040d", n))); err != nil {
					t.Fatal("incomplete inspection removed a release", n, err)
				}
			}
			if err := os.Remove(remove); err != nil {
				t.Fatal(err)
			}
			if removed, err := i.prune(t.Context()); err != nil || removed != 2 {
				t.Fatal("complete inspection did not resume normal pruning", removed, err)
			}
		})
	}
}

// Large unrelated executables, including an external symlink target, must not
// disable cleanup. Large actual launchers may contain references past the first
// buffer or straddling its boundary; an exact token at EOF is also significant.
func TestPruneScansLargeLaunchersWithoutBlockingOnUnrelatedFiles(t *testing.T) {
	i := pruningFixture(t, keepReleases+5)
	bin := filepath.Join(i.Home, ".local", "bin")
	outside := t.TempDir()
	for _, path := range []string{filepath.Join(bin, "unrelated"), filepath.Join(outside, "unrelated")} {
		if err := writeFile(path, []byte(strings.Repeat("x", 2*launcherReadBufferBytes)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "unrelated"), filepath.Join(bin, "unrelated-link")); err != nil {
		t.Fatal(err)
	}
	first, second, third, fourth := fmt.Sprintf("%040d", 0), fmt.Sprintf("%040d", 1), fmt.Sprintf("%040d", 2), fmt.Sprintf("%040d", 3)
	// The first token crosses a buffer boundary; the second is at EOF.
	large := strings.Repeat("x", launcherReadBufferBytes-20) + first + "\n" +
		"A" + third + "\n" + fourth + "f\n" +
		strings.Repeat("x", launcherReadBufferBytes) + second
	if err := writeFile(filepath.Join(outside, "launcher"), []byte(large), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "launcher"), filepath.Join(bin, "launcher-link")); err != nil {
		t.Fatal(err)
	}
	if removed, err := i.prune(t.Context()); err != nil || removed != 3 {
		t.Fatal("unexpected prune result", removed, err)
	}
	for _, revision := range []string{first, second} {
		if _, err := os.Stat(filepath.Join(i.Root, revision)); err != nil {
			t.Fatal("lost large-launcher revision", revision, err)
		}
	}
	for _, revision := range []string{third, fourth, fmt.Sprintf("%040d", 4)} {
		if _, err := os.Stat(filepath.Join(i.Root, revision)); !os.IsNotExist(err) {
			t.Fatal("unreferenced release retained", revision, err)
		}
	}
}

// Cancel on a deterministic context checkpoint rather than racing a timer
// against filesystem speed. This fixture has six releases and one launcher.
type pruneCancelAtCheck struct {
	context.Context
	cancel    context.CancelFunc
	remaining int
}

func (c *pruneCancelAtCheck) Err() error {
	c.remaining--
	if c.remaining == 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestPruneCancellationDuringLauncherInspectionKeepsAllReleases(t *testing.T) {
	i := pruningFixture(t, keepReleases+3)
	bin := filepath.Join(i.Home, ".local", "bin")
	if err := writeFile(filepath.Join(bin, "launcher"), []byte(strings.Repeat("x", 4*launcherReadBufferBytes)), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Entry census, launcher directory and walk entry checks precede the
	// first buffered reads. Require cancellation from that inspection.
	interrupted := &pruneCancelAtCheck{Context: ctx, cancel: cancel, remaining: 15}
	removed, err := i.prune(interrupted)
	if removed != 0 || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "read launcher") {
		t.Fatalf("expected interrupted launcher read before deletion: removed=%d err=%v", removed, err)
	}
	for n := range keepReleases + 3 {
		if _, err := os.Stat(filepath.Join(i.Root, fmt.Sprintf("%040d", n))); err != nil {
			t.Fatal("canceled inspection removed a release", n, err)
		}
	}
	if got, err := i.prune(t.Context()); got != 3 || err != nil {
		t.Fatalf("normal pruning did not resume: removed=%d err=%v", got, err)
	}
}

type cancelLauncherRead struct {
	cancel context.CancelFunc
	reads  int
}

func (r *cancelLauncherRead) Read(p []byte) (int, error) {
	r.reads++
	if r.reads > 1 {
		return 0, io.EOF
	}
	for n := range p {
		p[n] = 'x'
	}
	r.cancel()
	return len(p), nil
}

func TestScanLauncherStopsAtNextBoundedRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input := &cancelLauncherRead{cancel: cancel}
	if err := scanLauncherRevisions(ctx, input, func(string) {}); !errors.Is(err, context.Canceled) || input.reads != 1 {
		t.Fatalf("continued reading after cancellation: %d reads, %v", input.reads, err)
	}
}
