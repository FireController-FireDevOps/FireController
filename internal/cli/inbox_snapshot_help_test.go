package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestSelectedInboxSnapshotHelpDoesNotAdvertiseOtherWorker(t *testing.T) {
	var out, diagnostics bytes.Buffer
	if code := Run([]string{"help", "inbox", "snapshot"}, nil, &out, &diagnostics); code != ExitSuccess {
		t.Fatal(code, diagnostics.String())
	}
	for _, flag := range []string{"--limit N", "--cursor CURSOR", "--unread", "--unacknowledged", "--newest", "--assignment-after EVENT_CURSOR"} {
		if !strings.Contains(out.String(), flag) {
			t.Fatalf("missing %s", flag)
		}
	}
	if strings.Contains(out.String(), "--worker") {
		t.Fatal("snapshot help advertised other worker")
	}
	if _, ok := parseInvocation([]string{"inbox", "snapshot", "--worker", "other"}); ok {
		t.Fatal("snapshot accepted other worker")
	}
}

func TestAssignmentInboxCLIOptInsAndRecoveryArgs(t *testing.T) {
	for _, args := range [][]string{{"inbox", "events", "--cursor", "saved", "--include-assignments"}, {"inbox", "wait", "--cursor", "saved", "--include-assignments"}} {
		call, ok := parseInvocation(args)
		if !ok || !call.assignments {
			t.Fatal(args, call)
		}
	}
	call, ok := parseInvocation([]string{"inbox", "snapshot", "--assignment-after", "saved"})
	if !ok || call.assignmentAfter != "saved" {
		t.Fatal(call)
	}
	for _, args := range [][]string{
		{"inbox", "snapshot", "--assignment-after", "saved", "--cursor", "page"},
		{"inbox", "snapshot", "--assignment-after", " bad"},
		{"inbox", "events", "--cursor", "saved", "--include-assignments=true"},
		{"inbox", "wait", "--cursor", "saved", "--include-assignments", "--include-assignments"},
		{"inbox", "list", "--assignment-after", "saved"},
	} {
		if _, ok := parseInvocation(args); ok {
			t.Fatal("accepted", args)
		}
	}
}
