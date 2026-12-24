package mcpadapter

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func TestRestoreIDPrefixesAcceptsOnlyAFullUnambiguousID(t *testing.T) {
	hex := strings.Repeat("0a", 16)
	schema := map[string]any{"properties": map[string]any{
		"evidence_id": prefixedID("review_evidence_"), "note": map[string]any{"type": "string"},
	}}
	for raw, want := range map[string]string{
		`{"evidence_id": "` + hex + `","note":"x"}`: `{"evidence_id": "review_evidence_` + hex + `","note":"x"}`,
		// Everything below is left for the parser to judge.
		`{"evidence_id":"review_evidence_` + hex + `"}`:             "",
		`{"evidence_id":"review_run_` + hex + `"}`:                  "",
		`{"evidence_id":"` + hex[:8] + `"}`:                         "",
		`{"evidence_id":"` + strings.ToUpper(hex) + `"}`:            "",
		`{"evidence_id":"` + hex + `","evidence_id":"` + hex + `"}`: "",
		`{"evidence_id":"` + hex + `","note":"` + hex + `"}`:        "",
		`{"note":"` + hex + `"}`:                                    "",
		`{"evidence_id":["` + hex + `"]}`:                           "",
		`null`:                                                      "",
		`not json`:                                                  "",
	} {
		if want == "" {
			want = raw
		}
		if got := string(restoreIDPrefixes(schema, json.RawMessage(raw))); got != want {
			t.Errorf("%s became %s, want %s", raw, got, want)
		}
	}
}

func TestReviewIDSchemasAdmitABareID(t *testing.T) {
	hex := strings.Repeat("0a", 16)
	fields := 0
	definitions := append(reviewDefinitions(), reviewControlDefinitions()...)
	definitions = append(definitions, reviewBatchDefinitions()...)
	definitions = append(definitions, subagentDefinitions()...)
	definitions = append(definitions, operationStatusDefinition(), externalHostedSettlementDefinition())
	for _, tool := range definitions {
		properties, _ := tool.schema["properties"].(map[string]any)
		for name, value := range properties {
			property, _ := value.(map[string]any)
			pattern, _ := property["pattern"].(string)
			if !strings.Contains(pattern, "{32}") {
				continue
			}
			fields++
			if !regexp.MustCompile(pattern).MatchString(hex) || !prefixedIDPattern.MatchString(pattern) {
				t.Errorf("%s %s refuses a full ID without its prefix: %s", tool.name, name, pattern)
			}
		}
	}
	if fields < 15 {
		t.Fatalf("only %d ID fields were checked", fields)
	}
}
