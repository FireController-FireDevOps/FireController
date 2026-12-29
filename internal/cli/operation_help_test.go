package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectionHelpNeedsNoProfileOrConnection(t *testing.T) {
	for _, operation := range []string{"reviews start", "reviews request", "reviews operation", "reviews run-read", "health"} {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var out, errout bytes.Buffer
		args := append([]string{"--profiles-file", "/missing/private-profile.json"}, strings.Fields(operation)...)
		code := RunContext(ctx, append(args, "--help"), nil, &out, &errout)
		if code != ExitSuccess || errout.Len() != 0 || !strings.Contains(out.String(), operation) || out.Len() > 4096 || strings.Contains(out.String(), "private-profile") {
			t.Fatalf("%s: %d %s %s", operation, code, &out, &errout)
		}
	}
}

func TestHealthHelpListsAcceptedOperationArguments(t *testing.T) {
	var out, errout bytes.Buffer
	if code := RunContext(t.Context(), []string{"health", "--help"}, nil, &out, &errout); code != ExitSuccess || errout.Len() != 0 {
		t.Fatalf("health help failed: %d", code)
	}
	for _, usage := range []string{
		"health list [--all] [--limit N]",
		"health read ISSUE_ID",
		"health resolve ISSUE_ID --note TEXT --key KEY",
		"health settings",
		"health settings-set --home PROJECT_ID [--operator WORKER_ID]... --key KEY",
		"health test-push --key KEY",
		"health report KIND --state open|resolved [--detail TEXT] [--reference ID] [--worker WORKER_ID] --key KEY",
	} {
		if !strings.Contains(out.String(), usage) {
			t.Fatalf("health help is missing %q", usage)
		}
	}
}

func TestJobSummaryHelpSeparatesReadFromMutation(t *testing.T) {
	for _, command := range []string{"summary", "summary-set"} {
		var out, errout bytes.Buffer
		if code := RunContext(t.Context(), []string{"jobs", command, "--help"}, nil, &out, &errout); code != ExitSuccess || errout.Len() != 0 {
			t.Fatalf("%s: %d %s", command, code, &errout)
		}
		raw := out.String()
		if strings.Contains(raw, `"required":null`) {
			t.Fatal("missing required arguments")
		}
		if command == "summary" && strings.Contains(raw, "--body") {
			t.Fatal("read help advertises mutation")
		}
		if command == "summary-set" {
			for _, hint := range []string{"--body-file PATH", "exactly one", "--title= and --body=", "--body-file summary.md"} {
				if !strings.Contains(raw, hint) {
					t.Fatalf("missing %q in %s", hint, raw)
				}
			}
		}
	}
}

func TestInboxDeliveryHelpPointsToCurrentDocumentation(t *testing.T) {
	var out, errout bytes.Buffer
	if code := RunContext(t.Context(), []string{"--profiles-file", "/missing/private-profile.json", "inbox", "delivery", "--help"}, nil, &out, &errout); code != ExitSuccess || errout.Len() != 0 {
		t.Fatalf("inbox delivery help: %d %s", code, &errout)
	}
	var help operationHelpResponse
	if err := json.Unmarshal(out.Bytes(), &help); err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(filepath.Join(docRepoRoot, help.Documentation))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(doc, []byte("inbox delivery MESSAGE_ID")) {
		t.Fatalf("help documentation %q does not describe inbox delivery", help.Documentation)
	}
}
