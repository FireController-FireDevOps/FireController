package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestSelectedInboxListHelpUsesActualAttentionFilters(t *testing.T) {
	var out, diagnostics bytes.Buffer
	if code := Run([]string{"inbox", "list", "--help"}, nil, &out, &diagnostics); code != ExitSuccess {
		t.Fatal(code, diagnostics.String())
	}
	for _, flag := range []string{"--worker ID", "--attention", "--unread", "--unacknowledged", "--newest", "--limit N", "--cursor CURSOR"} {
		if !strings.Contains(out.String(), flag) {
			t.Fatalf("missing %s", flag)
		}
	}
	for _, unsupported := range []string{"--all", "--sent"} {
		if strings.Contains(out.String(), unsupported) {
			t.Fatalf("unsupported %s", unsupported)
		}
	}
	if _, ok := parseInvocation([]string{"inbox", "list", "--attention", "--newest", "--limit", "1", "--unacknowledged"}); !ok {
		t.Fatal("advertised flags rejected")
	}
}
