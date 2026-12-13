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

func TestRedactURIKeepsOrdinaryDiagnosticText(t *testing.T) {
	const context = "automation_authorization_changed while processing a review"
	want := context + " at [redacted] then continue"
	for _, uri := range []string{
		"https://fixture.example/status",
		"fixture+transport://fixture.example/status",
		"Fixture-Transport.v2://fixture.example/status",
		"file:///fixture/status",
		"MAILTO:diagnostics@fixture.example",
	} {
		if got := redact(context + " at " + uri + " then continue"); got != want {
			t.Fatalf("unexpected redacted detail for scheme %q: %q", strings.SplitN(uri, ":", 2)[0], got)
		}
	}
}

func TestRedactLocalPathsKeepsDiagnosticLabels(t *testing.T) {
	const prefix = "automation_authorization_changed backup/read at "
	const suffix = " then continue"
	for _, path := range []string{
		`/fixture/local/settings.json`,
		`"~/fixture/with spaces/settings.json"`,
		`'Q:\Fixture Folder\settings.json'`,
		`\\fixture-host\placeholder\settings.json`,
	} {
		if got := redact(prefix + path + suffix); got != prefix+"[redacted]"+suffix {
			t.Fatalf("local placeholder redaction changed diagnostic context: %q", got)
		}
	}
}
