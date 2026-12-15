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

func TestRedactExplicitCredentialFieldsPreservesDiagnostics(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{`Authorization: Basic SAMPLE then retry`, `Authorization: Basic [redacted] then retry`},
		{`{"authorization":"bearer DEMO","code":"review_operations_list"}`, `{"authorization":"bearer [redacted]","code":"review_operations_list"}`},
		{`access_token='fixture value'; refresh-token=sample_value; status=automation_authorization_changed`, `access_token=[redacted]; refresh-token=[redacted]; status=automation_authorization_changed`},
		{`x-api-key: EXAMPLE, then continue`, `x-api-key: [redacted], then continue`},
	} {
		if got := redact(tt.input); got != tt.want {
			t.Fatalf("redact(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestRedactOtherAuthorizationSchemes(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`Authorization: Token SAMPLE then retry`, `Authorization: Token [redacted] then retry`},
		{`{"authorization":"Custom DEMO","status":"ready"}`, `{"authorization":"Custom [redacted]","status":"ready"}`},
		{`Proxy-Authorization: Custom 'sample words'; status=ready`, `Proxy-Authorization: Custom [redacted]; status=ready`},
		{"Authorization: Custom \"sample clipped\nstatus=ready", "Authorization: Custom [redacted] status=ready"},
		{"Authorization: Custom\nstatus=ready", "Authorization: Custom status=ready"},
	} {
		if redact(tc.input) != tc.want {
			t.Fatal("authorization field did not preserve neighboring diagnostics")
		}
	}
}

func TestRedactExplicitPasswordAndClientSecretFields(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{`password=SAMPLE; status=review_pending`, `password=[redacted]; status=review_pending`},
		{`client-secret='fixture phrase'; state=ready`, `client-secret=[redacted]; state=ready`},
		{`client_secret: EXAMPLE, then continue`, `client_secret: [redacted], then continue`},
		{`Client Secret = DEMO; retry pending`, `Client Secret = [redacted]; retry pending`},
	} {
		if got := redact(tt.input); got != tt.want {
			t.Fatal("explicit credential field was not redacted while retaining adjacent diagnostics")
		}
	}
}

func TestRedactQuotedCredentialFormattingKeepsAdjacentDiagnostics(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{`password="fixture \"unit\" sample"; status=ready`, `password=[redacted]; status=ready`},
		{`client_secret='fixture \'sample\''; next=refresh`, `client_secret=[redacted]; next=refresh`},
		{`api-key="fixture \\"; status=ready`, `api-key=[redacted]; status=ready`},
	} {
		if redact(tt.input) != tt.want {
			t.Fatal("quoted placeholder was not redacted with adjacent diagnostics intact")
		}
	}
}

func TestRedactAngleDelimitedLocalPaths(t *testing.T) {
	for _, path := range []string{"/sample/input", "C:/Sample Folder/input"} {
		const prefix = "checking <"
		const suffix = "> then review/apply"
		if got, want := redact(prefix+path+suffix), prefix+"[redacted]"+suffix; got != want {
			t.Fatalf("angle-delimited path redaction changed neighboring diagnostics: %q", got)
		}
	}
}

func TestRedactMultilineQuotedFieldKeepsAdjacentDiagnostics(t *testing.T) {
	for _, delimiter := range []rune{'"', '\''} {
		input := "password=" + string(delimiter) + "sample first line" + "\n" + "sample next line" + string(delimiter) + "; status=ready"
		if got := redact(input); got != "password=[redacted]; status=ready" {
			t.Fatal("multiline placeholder was not redacted while retaining adjacent diagnostics")
		}
	}
}

func TestRedactClippedQuotedPlaceholders(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`password="sample clipped`, "password=[redacted]"},
		{`client_secret='sample dangling\`, "client_secret=[redacted]"},
		{"status=working; api-key=\"sample line\nnext fragment", "status=working; api-key=[redacted]"},
		{`token="`, "token=[redacted]"},
	} {
		if redact(tc.input) != tc.want {
			t.Fatal("a clipped quoted placeholder was not fully redacted")
		}
	}
}

func TestRedactAuthTokenFieldSpellings(t *testing.T) {
	for _, name := range []string{"authToken", "auth_token", "auth-token"} {
		input := `{"` + name + `":"placeholder","status":"ready"}`
		want := `{"` + name + `":[redacted],"status":"ready"}`
		if got := redact(input); got != want {
			t.Errorf("redaction failed to retain the diagnostic context for %s", name)
		}
	}
}

func TestRedactWrappedQuotedDiagnosticFields(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"{\"password\":\n \"sample\",\"status\":\"ready\"}", "{\"password\":  [redacted],\"status\":\"ready\"}"},
		{"authToken=\r\n\t'placeholder'\nstatus=ready", "authToken=   [redacted] status=ready"},
		{"password=\nstatus=ready", "password= status=ready"},
	} {
		if redact(tc.input) != tc.want {
			t.Fatal("wrapped field redaction did not preserve neighboring diagnostics")
		}
	}
}
