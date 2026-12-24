package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"
)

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
