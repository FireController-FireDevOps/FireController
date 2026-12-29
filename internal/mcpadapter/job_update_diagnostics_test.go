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
