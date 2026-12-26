package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestSelectedRetiredImportHelpRefusesWithoutAdvertisingWrite(t *testing.T) {
	for _, path := range [][]string{{"import", "apply", "--help"}, {"map", "import-apply", "--help"}, {"import", "preview", "--help"}, {"map", "import-preview", "--help"}} {
		var out, diag bytes.Buffer
		if code := Run(path, nil, &out, &diag); code != ExitUsage || out.Len() != 0 || !strings.Contains(diag.String(), "feature_removed") || !strings.Contains(diag.String(), "Do not retry") || strings.Contains(diag.String(), "--key KEY") {
			t.Fatal("removed import help advertised an old writable interface", out.String(), diag.String())
		}
	}
}
