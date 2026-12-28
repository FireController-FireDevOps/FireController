package mcpadapter

import (
	"regexp"
	"slices"
	"strings"
	"testing"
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
