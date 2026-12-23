package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoordinationImportApplyHelpRequiresExplicitDestinationHandoff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	missing := filepath.Join(t.TempDir(), "not-read.json")
	var out, diagnostic bytes.Buffer
	if code := RunContext(ctx, []string{"--profiles-file", missing, "import", "apply", "--help"}, nil, &out, &diagnostic); code != 0 || diagnostic.Len() != 0 {
		t.Fatalf("local import help unavailable: %d %s", code, diagnostic.String())
	}
	var help operationHelpResponse
	if err := json.Unmarshal(out.Bytes(), &help); err != nil {
		t.Fatal(err)
	}
	if help.Documentation != "docs/legacy-adoption.md" {
		t.Fatalf("handoff instructions missing owning documentation: %+v", help)
	}
	semantics := strings.Join(help.Semantics, " ")
	for _, want := range []string{"not an automatic Remote MCP or Codex wake", "explicit destination-worker handoff", "non-completed assignments or unacknowledged messages", "confirmed or recovered receipt", "current inbox and assigned jobs", "own bindings"} {
		if !strings.Contains(semantics, want) {
			t.Errorf("apply help missing %q: %s", want, semantics)
		}
	}
}
