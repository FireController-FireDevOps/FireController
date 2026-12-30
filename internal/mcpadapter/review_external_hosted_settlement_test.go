package mcpadapter

import (
	"testing"
)

func TestMCPExternalHostedSettlementLocalContract(t *testing.T) {
	const input = `{"idempotency_key":"first","pull_number":7,"count_round":false,"runs":[{"run_id":"review_run_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","findings":[]}]}`
	a, err := externalHostedSettlementArguments([]byte(input))
	if err != nil || a.key != "first" || a.pullNumber != 7 || len(a.externalHostedSettlement.Runs) != 1 || a.externalHostedSettlement.CountRound {
		t.Fatal("request changed", err)
	}
	if _, err := externalHostedSettlementArguments([]byte(`{"idempotency_key":null,` + input[1:])); err == nil {
		t.Fatal("duplicate key accepted")
	}

}
