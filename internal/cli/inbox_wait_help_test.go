package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestSelectedInboxWaitHelpRequiresCursorAndReadOnlyFlags(t *testing.T) {
	var out, diagnostic bytes.Buffer
	if code := Run([]string{"inbox", "wait", "--help"}, nil, &out, &diagnostic); code != ExitSuccess {
		t.Fatal(code, diagnostic.String())
	}
	if !strings.Contains(out.String(), "--cursor EVENT_CURSOR") || !strings.Contains(out.String(), "--wait-seconds N") || !strings.Contains(out.String(), "--include-assignments") || strings.Contains(out.String(), "--key") {
		t.Fatal("wait help drift", out.String())
	}
	if _, ok := parseInvocation([]string{"inbox", "wait"}); ok {
		t.Fatal("quiet wait accepted absent cursor")
	}
	if _, ok := parseInvocation([]string{"inbox", "wait", "--cursor", "cursor", "--limit", "1", "--wait-seconds", "1"}); !ok {
		t.Fatal("quiet wait help syntax rejected")
	}
}
