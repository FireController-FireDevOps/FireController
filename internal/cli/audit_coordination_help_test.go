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

func TestWorkerControlsHelpKeepsTargetAndActorSeparate(t *testing.T) {
	for _, pair := range []struct {
		group    string
		commands []string
	}{
		{"jobs", []string{"primary", "primary-history", "primary-clear", "primary-set"}},
		{"workers", []string{"pause-state", "pause-history", "pause", "resume"}},
	} {
		var index, diag bytes.Buffer
		if Run([]string{pair.group, "help"}, nil, &index, &diag) != ExitSuccess {
			t.Fatal(diag.String())
		}
		for _, op := range pair.commands {
			var out bytes.Buffer
			args := []string{pair.group, op, "--help"}
			if !strings.Contains(index.String(), strings.Join(args, " ")) || Run(args, nil, &out, &diag) != ExitSuccess || !strings.Contains(out.String(), "--worker ID") || !strings.Contains(out.String(), "acting identity") {
				t.Fatal(args, index.String(), out.String(), diag.String())
			}
		}
	}
}
