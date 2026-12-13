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
