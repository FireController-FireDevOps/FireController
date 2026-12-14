package cli

import (
	"path/filepath"
	"testing"
)

func TestHistoryExportPathsKeepRegularDestination(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "report.json")
	got, parent, ok := historyExportPaths(file)
	if !ok || got != file || parent != dir {
		t.Fatalf("export paths got %q, %q, %t", got, parent, ok)
	}
}

func TestHistoryExportPathsRejectDirectoryForm(t *testing.T) {
	file := filepath.Join(t.TempDir(), "report.json")
	for _, suffix := range []string{"/", string(filepath.Separator)} {
		if _, _, ok := historyExportPaths(file + suffix); ok {
			t.Fatalf("accepted a directory-form export destination ending in %q", suffix)
		}
	}
}
