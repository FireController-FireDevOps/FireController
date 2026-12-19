package client

import (
	"strings"
	"testing"
)

func TestCIWatchMainJobAllowsProviderRepositoryNames(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	pin := CIWatchTarget{HeadSHA: head, BaseSHA: base, MainJob: &CIMainJobRequest{WorkflowID: 99, Name: "Build"}}
	item := CIWatchTargetResult{ObservedHeadSHA: head, ObservedBaseSHA: base, ObservedAt: "2026-01-01T00:00:00Z", Selection: "head", State: "pending", MainJob: &CIMainJobObservation{WorkflowID: 99, Name: "Build", RunID: 123, RunAttempt: 2, Status: "queued"}}
	for _, repo := range []string{"repo", ".github", "_tools", "-fixtures"} {
		t.Run(repo, func(t *testing.T) {
			item.MainJob.RunURL = "https://github.com/owner/" + repo + "/actions/runs/123"
			if !validCIMainJobObservation(item, pin) {
				t.Fatal("canonical provider URL refused")
			}
		})
	}
	item.MainJob.RunURL = "https://github.com/owner/.github/actions/runs/124"
	if validCIMainJobObservation(item, pin) {
		t.Fatal("different run was accepted")
	}
}
