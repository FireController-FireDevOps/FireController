package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestActionsRunDiagnosticCLISelectorsAndOfflineHelp(t *testing.T) {
	for _, args := range [][]string{{"--run", "50", "--attempt", "2"}, {"--run=50", "--attempt=2", "--limit=20"}, {"--run=50", "--attempt=2", "--wait-seconds", "900"}} {
		call, ok := parseInvocation(append([]string{"reviews", "actions-run"}, args...))
		if !ok || call.actionsRunDiagnostic == nil || call.mutation != nil {
			t.Fatal(call, ok)
		}
	}
	for _, args := range [][]string{nil, {"--run", "50"}, {"--run", "0", "--attempt", "2"}, {"--run", "01", "--attempt", "2"}, {"--run", "-1", "--attempt", "2"}, {"--run", "50", "--attempt", "0"}, {"--run", "50", "--attempt", "2", "--limit", "0"}, {"--run", "50", "--attempt", "2", "--limit", "21"}, {"--run", "50", "--attempt", "2", "--wait-seconds", "901"}, {"--run", "50", "--attempt", "2", "--run", "51"}, {"--run", "50", "--attempt", "2", "--repository", "other/repo"}, {"--run", "50", "--attempt", "2", "--cancel"}, {"--run", "50", "--attempt", "2", "--key", "no"}} {
		var out, diag bytes.Buffer
		code := RunContext(t.Context(), append([]string{"--profiles-file", "/missing", "reviews", "actions-run"}, args...), nil, &out, &diag)
		if code != ExitUsage || out.Len() != 0 || !strings.Contains(diag.String(), "invalid_arguments") {
			t.Fatal("invalid args reached profile", args, code, out.String(), diag.String())
		}
	}
	var out, diag bytes.Buffer
	if code := RunContext(t.Context(), []string{"--profiles-file", "/missing", "reviews", "actions-run", "--help"}, nil, &out, &diag); code != 0 || diag.Len() != 0 || !strings.Contains(out.String(), "No logs") || !strings.Contains(out.String(), "docs/provider-observations.md") {
		t.Fatal(code, out.String(), diag.String())
	}
}

func TestActionsJobLogOfflineHelpExplainsReturnedOffsets(t *testing.T) {
	var out, diag bytes.Buffer
	args := []string{"--profiles-file", "/missing", "reviews", "actions-job-log", "--help"}
	if code := RunContext(t.Context(), args, nil, &out, &diag); code != 0 || diag.Len() != 0 {
		t.Fatal(code, out.String(), diag.String())
	}
	for _, want := range []string{
		"resume_offset with --scan-from",
		"--offset 0 to start or a returned next_offset",
		"next_offset is absent, unchanged",
		"actions_job_log_line_exceeds_page_window",
		"do not guess offsets",
		"No automatic pagination",
		"docs/provider-observations.md",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in offline help: %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "--offset 4096") {
		t.Fatal("help still suggests a guessed cursor")
	}
}

func TestActionsRunWaitBounds(t *testing.T) {
	for _, n := range []string{"0", "90", "900", "901", "-1"} {
		args, ok := parseActionsRunDiagnostic([]string{"--run", "50", "--attempt", "2", "--wait-seconds", n})
		if ok != (n != "901" && n != "-1") || ok && n == "90" && args.WaitSeconds != 90 {
			t.Fatal(n, ok, args)
		}
	}
}
