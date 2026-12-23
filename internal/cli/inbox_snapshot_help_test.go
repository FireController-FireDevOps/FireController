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
	for _, flag := range []string{"--limit N", "--cursor CURSOR", "--unread", "--unacknowledged"} {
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
