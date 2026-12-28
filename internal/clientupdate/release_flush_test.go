//go:build !windows

package clientupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func syncReleaseFixture(t *testing.T) string {
	t.Helper()
	source, outside := t.TempDir(), t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a", "nested/b"} {
		write(filepath.Join(source, name), "fixture")
	}
	write(filepath.Join(outside, "never"), "unrelated")
	for link, target := range map[string]string{
		"file-link":  filepath.Join(outside, "never"),
		"dir-link":   outside,
		"local-link": "nested/b",
	} {
		if err := os.Symlink(target, filepath.Join(source, link)); err != nil {
			t.Fatal(err)
		}
	}
	return source
}

func TestSyncReleaseFlushesOnlyStagedRegularFiles(t *testing.T) {
	source := syncReleaseFixture(t)
	var visited []string
	err := syncReleaseWith(t.Context(), source, func(root *os.Root, path string) error {
		visited = append(visited, path)
		if path == "a" {
			return errors.New("controlled flush failure") // Still attempt later staged files.
		}
		return syncStagedFile(root, path)
	})
	if err != nil || !reflect.DeepEqual(visited, []string{"a", "nested/b"}) {
		t.Fatal("unexpected staged flush", visited, err)
	}
	// Actual implementation refuses a direct attempt to open the link, too.
	root, err := os.OpenRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := syncStagedFile(root, "file-link"); err == nil {
		t.Fatal("flushed a link outside staged release")
	}
	if err := syncStagedFile(root, "dir-link/never"); err == nil {
		t.Fatal("flushed a file through a parent outside staged release")
	}
	if err := syncStagedFile(root, "local-link"); err == nil {
		t.Fatal("flushed a link inside staged release")
	}
	if err := syncStagedFile(root, "nested/b"); err != nil {
		t.Fatal("could not flush a regular nested file", err)
	}
	if err := syncStagedFile(root, "nested"); err == nil {
		t.Fatal("flushed a directory")
	}
}

func TestSyncReleaseCancellationStopsBeforeRemainingFiles(t *testing.T) {
	source := syncReleaseFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var visited []string
	err := syncReleaseWith(ctx, source, func(_ *os.Root, path string) error {
		visited = append(visited, path)
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(visited, []string{"a"}) {
		t.Fatal("flush ignored cancellation", visited, err)
	}
}
