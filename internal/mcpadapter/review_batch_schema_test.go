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

func TestReviewBatchTextSchemaAndDecoderBounds(t *testing.T) {
	for _, tool := range reviewBatchDefinitions() {
		t.Run(tool.name, func(t *testing.T) {
			encoded, err := json.Marshal(tool.schema)
			if err != nil {
				t.Fatal(err)
			}
			var schema jsonschema.Schema
			if err = json.Unmarshal(encoded, &schema); err != nil {
				t.Fatal(err)
			}
			rule, err := schema.Resolve(nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name, text          string
				schemaOK, decoderOK bool
			}{
				{"empty", "", false, false},
				{"ascii blank", " \t\r\n", false, false},
				{"unicode blank", "\u0085\u00a0\u1680\u2000\u200a\u2028\u2029\u202f\u205f\u3000", false, false},
				{"nonblank", " \t checked\n", true, true},
				{"unicode nonblank", "\u3000é\u00a0", true, true},
				{"ascii exact", strings.Repeat("x", 2048), true, true},
				{"ascii too long", strings.Repeat("x", 2049), false, false},
				{"multibyte exact", strings.Repeat("é", 1024), true, true},
				{"multibyte too many bytes", strings.Repeat("é", 1025), true, false},
				{"four byte exact", strings.Repeat("🙂", 512), true, true},
				{"four byte too many bytes", strings.Repeat("🙂", 513), true, false},
				{"control rejected by decoder", "checked\x01", true, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					item := map[string]any{"finding": 0, "disposition": "accepted", "reason": tc.text}
					if tool.name == "review_findings_fix" {
						item = map[string]any{"finding": 0, "expected_sha": "", "fix_sha": strings.Repeat("a", 40), "proof_note": tc.text}
					}
					instance := map[string]any{"evidence_id": "review_evidence_" + strings.Repeat("a", 32), "expected_revision": 0, "idempotency_key": "batch", "items": []any{item}}
					raw, err := json.Marshal(instance)
					if err != nil {
						t.Fatal(err)
					}
					var wire any
					if err := json.Unmarshal(raw, &wire); err != nil {
						t.Fatal(err)
					}
					schemaErr := rule.Validate(wire)
					_, decoderErr := reviewBatchArguments(tool.name, raw)
					if (schemaErr == nil) != tc.schemaOK || (decoderErr == nil) != tc.decoderOK {
						t.Errorf("schema accepted=%t; decoder accepted=%t; want schema=%t decoder=%t", schemaErr == nil, decoderErr == nil, tc.schemaOK, tc.decoderOK)
					}
				})
			}
		})
	}
}
