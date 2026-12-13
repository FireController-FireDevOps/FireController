package instancehealth

import (
	"strings"
	"testing"
)

func TestRedactKeepsErrorCodesAndDropsTokens(t *testing.T) {
	const tokenBody = "AbCdEf0123456789AbCdEf0123"
	const host = "redaction-host.example"
	const path = "/redaction-route"
	got := redact("review_operations_list failed: automation_authorization_changed then ghp_" + tokenBody + " at https://" + host + path)
	for _, keep := range []string{"review_operations_list", "automation_authorization_changed"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("redact dropped %q: %q", keep, got)
		}
	}
	for _, drop := range []string{"ghp_", tokenBody, "https://", host, path} {
		if strings.Contains(got, drop) {
			t.Fatalf("redact retained part of a token or destination: %q", got)
		}
	}
}
