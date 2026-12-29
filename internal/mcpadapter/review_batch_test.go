package mcpadapter

import (
	"strings"
	"testing"
)

func TestMCPBatchLocalContract(t *testing.T) {
	const input = `{"idempotency_key":"first","evidence_id":"review_evidence_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","expected_revision":0,"items":[{"finding":0,"disposition":"accepted","reason":"verified"}]}`
	a, err := reviewBatchArguments("review_findings_decide", []byte(input))
	if err != nil || a.key != "first" || len(a.reviewDecisionBatch.Items) != 1 || a.reviewDecisionBatch.Items[0].Reason != "verified" {
		t.Fatal("request changed", err)
	}
	if _, err := reviewBatchArguments("review_findings_decide", []byte(`{"idempotency_key":null,`+input[1:])); err == nil {
		t.Fatal("duplicate key accepted")
	}
	unlisted := strings.Replace(input, `"finding":0`, `"finding":0,"severity":"high"`, 1)
	if _, err := reviewBatchArguments("review_findings_decide", []byte(unlisted)); err == nil {
		t.Fatal("accepted unadvertised severity")
	}
}
