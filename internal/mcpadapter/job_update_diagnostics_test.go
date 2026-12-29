package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"
)

// Exercise only the diagnostic formatter with synthetic editor values.
func TestJobUpdateDiagnosticNamesRefusedEditField(t *testing.T) {
	for _, tc := range []struct {
		name, edits, want string
	}{
		{"null dependency list", `{"blocked_by":null}`, "blocked_by:"},
		{"invalid dependency reference", `{"blocked_by":["example/invalid"]}`, "blocked_by:"},
		{"combined dependency fields", `{"blocked_by":[],"add_blocker":{"kind":"text","text":"example"}}`, "blocked_by:"},
		{"combined status fields", `{"status":"completed","add_blocker":{"kind":"text","text":"example"}}`, "status:"},
		{"evidence text", `{"progress":{"evidence":["example\u0001"]}}`, "progress.evidence:"},
		{"empty edit", `{}`, "Supply at least one valid edit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]json.RawMessage{"expected_revision": json.RawMessage("1")}
			if err := json.Unmarshal([]byte(tc.edits), &fields); err != nil {
				t.Fatal(err)
			}
			d := invalidJobUpdatePatch(fields)
			if !strings.Contains(d.Message, tc.want) || strings.Contains(d.Message, "example") {
				t.Fatalf("diagnostic = %q, want %q without authored text", d.Message, tc.want)
			}
		})
	}
}

func TestJobUpdateDiagnosticNamesRefusedSummaryRevision(t *testing.T) {
	for _, tc := range []struct {
		name, note, want string
	}{
		{"negative", `{"title":"example","body":"example","expected_revision":-1}`, "what_changed.expected_revision:"},
		{"null", `{"title":"example","body":"example","expected_revision":null}`, "what_changed.expected_revision:"},
		{"fractional", `{"title":"example","body":"example","expected_revision":1.5}`, "what_changed.expected_revision:"},
		{"string", `{"title":"example","body":"example","expected_revision":"1"}`, "what_changed.expected_revision:"},
		{"upper bound", `{"title":"example","body":"example","expected_revision":9223372036854775807}`, "what_changed.expected_revision:"},
		{"overflow", `{"title":"example","body":"example","expected_revision":9223372036854775808}`, "what_changed.expected_revision:"},
		{"omitted revision, missing body", `{"title":"example"}`, "what_changed:"},
		{"zero revision, missing body", `{"title":"example","expected_revision":0}`, "what_changed:"},
		{"maximum writable revision, missing body", `{"title":"example","expected_revision":9223372036854775806}`, "what_changed:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]json.RawMessage{
				"expected_revision": json.RawMessage("1"),
				"what_changed":      json.RawMessage(tc.note),
			}
			d := invalidJobUpdatePatch(fields)
			if !strings.HasPrefix(d.Message, tc.want) || strings.Contains(d.Message+d.Action, "example") || !strings.Contains(d.Action, "No request was sent") {
				t.Fatalf("diagnostic = %q, want %q without authored text", d.Message, tc.want)
			}
			if tc.want == "what_changed.expected_revision:" && (!strings.Contains(d.Message, "at least 0") || !strings.Contains(d.Message, "below 9223372036854775807") || !strings.Contains(d.Message, "omit")) {
				t.Fatalf("revision diagnostic does not describe bounds and omission: %q", d.Message)
			}
		})
	}
}
