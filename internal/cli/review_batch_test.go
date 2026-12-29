package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCLIBatchLocalContract(t *testing.T) {
	path := filepath.Join(t.TempDir(), "input.json")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const doc = `{"expected_revision":0,"items":[{"finding":0,"disposition":"accepted","reason":"verified","severity":"high","severity_reason":"data loss"}]}`
	write(doc)
	args := []string{"review_evidence_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "--file", path, "--key", "first"}
	c, ok := parseReviewBatch("decide-batch", args)
	if !ok || len(c.reviewDecisionBatch.Items) != 1 || c.reviewDecisionBatch.Items[0].SeverityReason != "data loss" {
		t.Fatal("lost severity correction")
	}
	write(doc + "{}")
	if _, ok := parseReviewBatch("decide-batch", args); ok {
		t.Fatal("accepted trailing value")
	}
}
