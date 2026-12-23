package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWorkStyleArguments(t *testing.T) {
	basis := strings.Repeat("a", 64)
	good := `{"style":"develop","amount":"standard","branch":"next","changes":{"settings.review.auto_restack":""},"basis":"` + basis + `","idempotency_key":"k","target_project":"project_1","target_worker":"worker_1"}`
	args, err := parseArguments(workStyleSet, json.RawMessage(good))
	got := args.workStyle
	if err != nil || got.request.Style != "develop" || got.request.Amount != "standard" || got.request.Branch != "next" || got.request.Basis != basis || len(got.request.Changes) != 1 || got.key != "k" || got.project != "project_1" || got.worker != "worker_1" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{
		strings.Replace(good, `"target_project":"project_1",`, "", 1),
		strings.Replace(good, `"amount":"standard",`, "", 1),
		strings.Replace(good, `"style":"develop"`, `"style":"other"`, 1),
		strings.Replace(good, basis, "short", 1),
		strings.Replace(good, `"idempotency_key":"k",`, "", 1),
		strings.Replace(good, `"branch":"next"`, `"surprise":"next"`, 1),
	} {
		if _, err := parseArguments(workStyleSet, json.RawMessage(bad)); err == nil {
			t.Error("accepted", bad)
		}
	}
	if _, err := parseArguments(workStyleRead, json.RawMessage(`{"branch":"../x"}`)); err == nil {
		t.Error("accepted a branch name git refuses")
	}
}
