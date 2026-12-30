package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCLIExternalHostedSettlementLocalContract(t *testing.T) {
	path := filepath.Join(t.TempDir(), "input.json")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const doc = `{"count_round":false,"runs":[{"run_id":"review_run_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","findings":[]}]}`
	write(doc)
	args := []string{"--pr", "7", "--file", path, "--key", "first"}
	c, ok := parseExternalHostedSettlement(args)
	if !ok || c.pullNumber != 7 || c.externalHostedSettlement.CountRound || len(c.externalHostedSettlement.Runs) != 1 {
		t.Fatal("lost settlement identity")
	}
	write(`{"runs":[]}`)
	if _, ok := parseExternalHostedSettlement(args); ok {
		t.Fatal("accepted missing count")
	}
}
