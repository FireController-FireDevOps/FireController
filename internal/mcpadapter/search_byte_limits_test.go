package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSearchSchemaDocumentsUTF8ByteLimit(t *testing.T) {
	d := searchDefinition()
	query := d.schema["properties"].(map[string]any)["query"].(map[string]any)
	if query["maxLength"] != 200 || !strings.Contains(query["description"].(string), "200 UTF-8 bytes") || !strings.Contains(d.description, "200 UTF-8 bytes") {
		t.Fatal("search schema or tool description lost its byte limit")
	}
	for _, tc := range []struct {
		text   string
		accept bool
	}{
		{strings.Repeat("界", 66) + "ab", true},
		{strings.Repeat("界", 67), false},
		{strings.Repeat("界", 100), false},
	} {
		raw, err := json.Marshal(map[string]any{"query": tc.text})
		if err != nil {
			t.Fatal(err)
		}
		_, err = searchArguments(raw)
		if (err == nil) != tc.accept {
			t.Fatalf("search input with %d UTF-8 bytes: accepted=%v want %v", len(tc.text), err == nil, tc.accept)
		}
	}
}

func TestWhatChangedSchemaDocumentsUTF8ByteLimits(t *testing.T) {
	d := jobProgressDefinitions()[0]
	fields := d.schema["properties"].(map[string]any)["what_changed"].(map[string]any)["properties"].(map[string]any)
	title := fields["title"].(map[string]any)
	body := fields["body"].(map[string]any)
	if d.name != "job_update" || title["maxLength"] != 240 || body["maxLength"] != 2000 ||
		!strings.Contains(title["description"].(string), "240 UTF-8 bytes") ||
		!strings.Contains(body["description"].(string), "2,000 UTF-8 bytes") ||
		!strings.Contains(d.description, "240 UTF-8 bytes") || !strings.Contains(d.description, "2,000 UTF-8 bytes") {
		t.Fatal("what_changed schema or tool description lost its byte limits")
	}
	maxTitle, maxBody := strings.Repeat("界", 80), strings.Repeat("界", 666)+"ab"
	for _, tc := range []struct {
		title, body string
		accept      bool
	}{
		{maxTitle, maxBody, true},
		{maxTitle + "x", maxBody, false},
		{maxTitle, maxBody + "x", false},
		{strings.Repeat("界", 100), "body", false},
		{"", "", true},
		{"", "body", false},
	} {
		raw, err := json.Marshal(map[string]any{
			"job_id": "job-1", "idempotency_key": "key", "expected_revision": 1,
			"what_changed": map[string]any{"expected_revision": 0, "title": tc.title, "body": tc.body},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = jobProgressArguments("job_update", raw)
		if (err == nil) != tc.accept {
			t.Fatalf("what_changed with %d/%d UTF-8 bytes: accepted=%v want %v", len(tc.title), len(tc.body), err == nil, tc.accept)
		}
	}
}

func TestSearchAcceptsEscapedMaxCursor(t *testing.T) {
	cursor := strings.Repeat("A", 4096)
	raw := json.RawMessage(`{"query":"` + strings.Repeat(`\u0061`, 200) + `","kind":"job","cursor":"` + strings.Repeat(`\u0041`, 4096) + `"}`)
	args, err := parseArguments("project_search", raw)
	if err != nil || args.search.Cursor != cursor || args.search.Query != strings.Repeat("a", 200) {
		t.Fatalf("schema-valid escaped cursor refused: %v", err)
	}
	oversize := json.RawMessage(`{"query":"x","kind":"job","cursor":"` + strings.Repeat(`\u0041`, 4097) + `"}`)
	if _, err := parseArguments("project_search", oversize); err == nil {
		t.Fatal("decoded oversize cursor accepted")
	}
	oversizeQuery := json.RawMessage(`{"query":"` + strings.Repeat(`\u0061`, 201) + `"}`)
	if _, err := parseArguments("project_search", oversizeQuery); err == nil {
		t.Fatal("decoded oversize query accepted")
	}
	const bound = 32 << 10
	exactWire := append(json.RawMessage(strings.Repeat(" ", bound-len(raw))), raw...)
	if _, err := parseArguments("project_search", exactWire); err != nil {
		t.Fatal("exact wire limit refused", err)
	}
	oversizeWire := append(json.RawMessage(" "), exactWire...)
	if _, err := parseArguments("project_search", oversizeWire); err == nil {
		t.Fatal("oversize raw JSON accepted")
	}
	for _, extra := range []string{`,"query":"duplicate"}`, `,"unknown":1}`, `,"limit":null}`} {
		invalid := json.RawMessage(strings.TrimSuffix(string(raw), "}") + extra)
		if _, err := parseArguments("project_search", invalid); err == nil {
			t.Fatal("escaped search bypassed strict validation", extra)
		}
	}
	ordinary := json.RawMessage(strings.Repeat(" ", (16<<10)-2) + "{}")
	if _, err := parseArguments("context", ordinary); err != nil {
		t.Fatal("ordinary raw limit refused", err)
	}
	if _, err := parseArguments("context", append(json.RawMessage(" "), ordinary...)); err == nil {
		t.Fatal("search-specific wire limit widened unrelated read")
	}
}
