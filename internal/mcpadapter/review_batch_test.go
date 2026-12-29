package mcpadapter

import (
	"testing"
)

func TestMCPBatchLocalContract(t *testing.T) {
	const input = `{"idempotency_key":"first","evidence_id":"review_evidence_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","expected_revision":0,"items":[{"finding":0,"disposition":"accepted","reason":"verified","severity":"high","severity_reason":"data loss"}]}`
	a, err := reviewBatchArguments("review_findings_decide", []byte(input))
	if err != nil || a.key != "first" || len(a.reviewDecisionBatch.Items) != 1 || a.reviewDecisionBatch.Items[0].Severity != "high" {
		t.Fatal("request changed", err)
	}
	if _, err := reviewBatchArguments("review_findings_decide", []byte(`{"idempotency_key":null,`+input[1:])); err == nil {
		t.Fatal("duplicate key accepted")
	}

}
