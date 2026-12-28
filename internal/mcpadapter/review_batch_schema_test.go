package mcpadapter

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestReviewBatchSchemaMatchesParser(t *testing.T) {
	bare := strings.Repeat("a", 32)
	id := "review_evidence_" + bare
	for _, tool := range reviewBatchDefinitions() {
		fields := tool.schema["properties"].(map[string]any)
		evidence := fields["evidence_id"].(map[string]any)
		match := regexp.MustCompile(evidence["pattern"].(string))
		if match.MatchString(bare) || !match.MatchString(id) || evidence["minLength"] != len(id) || evidence["maxLength"] != len(id) {
			t.Errorf("%s evidence schema: %v", tool.name, evidence)
		}
		t.Run(tool.name, func(t *testing.T) {
			input, err := json.Marshal(tool.schema)
			if err != nil {
				t.Fatal(err)
			}
			var schema jsonschema.Schema
			if err = json.Unmarshal(input, &schema); err != nil {
				t.Fatal(err)
			}
			rule, err := schema.Resolve(nil)
			if err != nil {
				t.Fatal(err)
			}
			item := map[string]any{"finding": 0, "disposition": "accepted", "reason": "checked"}
			if tool.name == "review_findings_fix" {
				item = map[string]any{"finding": 0, "expected_sha": "", "fix_sha": strings.Repeat("a", 40), "proof_note": "checked"}
			}
			for _, tc := range []struct {
				key   string
				valid bool
			}{
				{"key", true}, {"!", true}, {"with spaces", true}, {"--literal=value", true},
				{strings.Repeat("x", 128), true}, {strings.Repeat("x", 129), false},
				{"", false}, {" ", false}, {" key", false}, {"key ", false}, {"pr-é", false},
				{"key\n", false}, {"interior\ttab", false}, {"key\x7f", false},
			} {
				t.Run(tc.key, func(t *testing.T) {
					raw, err := json.Marshal(map[string]any{"evidence_id": id, "expected_revision": 0, "idempotency_key": tc.key, "items": []any{item}})
					if err != nil {
						t.Fatal(err)
					}
					var instance any
					if err = json.Unmarshal(raw, &instance); err != nil {
						t.Fatal(err)
					}
					args, parsed := reviewBatchArguments(tool.name, raw)
					if schemaErr := rule.Validate(instance); (schemaErr == nil) != tc.valid || (parsed == nil) != tc.valid || tc.valid && args.key != tc.key {
						t.Errorf("schema=%v parser=%v key=%q", schemaErr, parsed, args.key)
					}
				})
			}
		})
	}
	dispositions := decisionDisposition["enum"].([]string)
	for _, value := range []string{"accepted", "rejected", "deferred"} {
		raw := `{"evidence_id":"` + id + `","expected_revision":0,"idempotency_key":"batch","items":[{"finding":0,"disposition":"` + value + `","reason":"checked"}]}`
		_, err := reviewBatchArguments("review_findings_decide", []byte(raw))
		if (err == nil) != slices.Contains(dispositions, value) || (err == nil) != (value != "deferred") {
			t.Errorf("%s: schema %v, parser %v", value, dispositions, err)
		}
	}
}
