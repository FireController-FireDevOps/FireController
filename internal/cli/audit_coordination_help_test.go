package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestSelectedImportHelpDistinguishesPreviewAndApplyGuards(t *testing.T) {
	for _, group := range []struct {
		path        []string
		fingerprint string
	}{
		{[]string{"import", "apply"}, "--preview SHA256"},
		{[]string{"map", "import-apply"}, "--preview-sha256 SHA256"},
	} {
		var out, diag bytes.Buffer
		if code := Run(append(group.path, "--help"), nil, &out, &diag); code != ExitSuccess || !strings.Contains(out.String(), group.fingerprint) || !strings.Contains(out.String(), "--key KEY") || !strings.Contains(out.String(), "bound worker") {
			t.Fatal("apply help lacks exact authority and recovery guards", out.String(), diag.String())
		}
	}
	for _, path := range [][]string{{"import", "preview", "--help"}, {"map", "import-preview", "--help"}} {
		var out, diag bytes.Buffer
		if code := Run(path, nil, &out, &diag); code != ExitSuccess || strings.Contains(out.String(), "--key KEY") || !strings.Contains(out.String(), "non-mutating") {
			t.Fatal("preview help advertised apply flags", out.String(), diag.String())
		}
	}
}
