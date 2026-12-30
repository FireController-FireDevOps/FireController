package mcpadapter

import (
	"bytes"
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const externalHostedSettlementTool = "review_external_hosted_settle"

func externalHostedSettlementArguments(data json.RawMessage) (arguments, error) {
	var in struct {
		PullNumber int64           `json:"pull_number"`
		Key        string          `json:"idempotency_key"`
		CountRound json.RawMessage `json:"count_round"`
		Runs       json.RawMessage `json:"runs"`
	}
	if len(data) > client.ExternalHostedSettlementMaxBytes+1024 || strictjson.Decode(data, &in) != nil || in.PullNumber < 1 || in.PullNumber > 2147483647 || !validKey(in.Key) {
		return arguments{}, invalidArguments()
	}
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(struct {
		CountRound json.RawMessage `json:"count_round"`
		Runs       json.RawMessage `json:"runs"`
	}{in.CountRound, in.Runs}); err != nil {
		return arguments{}, invalidArguments()
	}
	value, err := client.DecodeExternalHostedSettlementRequest(body.Bytes())
	if err != nil {
		return arguments{}, invalidReviewArguments(err)
	}
	return arguments{pullNumber: in.PullNumber, key: in.Key, externalHostedSettlement: value}, nil
}
