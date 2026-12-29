package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCLISubagentLocalContract(t *testing.T) {
	path := filepath.Join(t.TempDir(), "input.json")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const doc = `{"pull_number":7,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","reviewer":"Sol","scope":"queue","duration_seconds":0,"findings":[]}`
	write(doc)
	args := []string{"--file", path, "--key", "first"}
	c, ok := parseSubagentReview(invocation{subcommand: "subagent-record"}, args)
	if !ok || prepareSubagentReview(t.Context(), c.subagentReview) != nil || c.subagentReview.record.PullNumber != 7 {
		t.Fatal("record refused")
	}
	write(`{"pull_number":7}`)
	if prepareSubagentReview(t.Context(), c.subagentReview) == nil {
		t.Fatal("accepted incomplete record")
	}
}
