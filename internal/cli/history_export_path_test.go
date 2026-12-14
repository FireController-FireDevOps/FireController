package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoryExportPreflightRequiresFileForm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ordinary-capture.json")
	if err := prepareHistoryExport(path); err != nil {
		t.Fatalf("ordinary export file path rejected: %v", err)
	}
	for _, sep := range []string{"/", string(filepath.Separator)} {
		err := prepareHistoryExport(path + sep)
		if err == nil || !strings.Contains(err.Error(), "must name a file") {
			t.Fatalf("directory-form path did not return the file-path diagnostic: %v", err)
		}
	}
}
