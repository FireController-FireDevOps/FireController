//go:build !windows

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestHistoryExportDirectorySync(t *testing.T) {
	parent := t.TempDir()
	nested := filepath.Join(parent, "published")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := syncHistoryExportDirectory(nested); err != nil {
		t.Fatalf("sync ordinary publication directory: %v", err)
	}
	if err := syncHistoryExportDirectory(filepath.Join(parent, "not-created")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unknown directory must not count as durable: %v", err)
	}
}
