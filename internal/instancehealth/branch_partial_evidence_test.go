package instancehealth

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestIndexedRedSurvivesKnownSiblingCompletion(t *testing.T) {
	red := reviewprovider.CICheckRun{ID: 1, SuiteID: 10, Name: "red", Status: "completed", Conclusion: "failure"}
	sibling := reviewprovider.CICheckRun{ID: 2, SuiteID: 10, Name: "sibling", Status: "in_progress"}
	green := sibling
	green.Status, green.Conclusion = "completed", "success"
	for _, tc := range []struct {
		name   string
		final  []reviewprovider.CICheckRun
		retain bool
	}{
		{"known sibling completed", []reviewprovider.CICheckRun{red, green}, true},
		{"new differently named sibling", []reviewprovider.CICheckRun{red, green, {ID: 3, SuiteID: 10, Name: "new sibling", Status: "queued"}}, true},
		{"failure missing", []reviewprovider.CICheckRun{green}, false},
		{"new check identity", []reviewprovider.CICheckRun{red, green, {ID: 3, SuiteID: 10, Name: "red", Status: "queued"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			used := []reviewprovider.CICheckRun{red, sibling}
			workflows := map[int64]reviewprovider.ActionsHeadRun{10: {CheckSuiteID: 10, WorkflowID: 1, RunAttempt: 1, Status: "in_progress"}}
			confirmed, changed := discardSupersededRedChecks(reviewprovider.CIResultInventory{Checks: used}, workflows, used, tc.final)
			wantRun := reviewprovider.ActionsHeadRun{CheckSuiteID: 10, WorkflowID: 1, RunAttempt: 1, Status: "in_progress"}
			if !changed || (tc.retain && (!slices.Equal(confirmed.Checks, []reviewprovider.CICheckRun{red}) ||
				len(workflows) != 1 || workflows[10] != wantRun)) ||
				(!tc.retain && (len(confirmed.Checks) != 0 || len(workflows) != 0)) {
				t.Fatalf("incorrect proof retention: changed=%v checks=%+v workflows=%+v", changed, confirmed.Checks, workflows)
			}
		})
	}
}

type statusFallbackProbe struct {
	BranchCIReader
	code  string
	calls int
}

func (p *statusFallbackProbe) CIResults(context.Context, string, string) (reviewprovider.CIResultInventory, error) {
	return reviewprovider.CIResultInventory{}, &reviewprovider.Error{Code: p.code}
}

func (p *statusFallbackProbe) CIStatuses(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	p.calls++
	return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head, Statuses: []reviewprovider.CICommitStatus{{ID: 7, Context: "external", State: "failure"}}}, nil
}

func TestBranchStatusFallbackNeverConfirmsCheckInventory(t *testing.T) {
	for _, code := range []string{"provider_unavailable", "provider_invalid_response"} {
		t.Run(code, func(t *testing.T) {
			p := &statusFallbackProbe{code: code}
			inv, statusOnly, err := branchCIWithStatusFallback(t.Context(), p, "owner/repo", "head")
			if code != "provider_unavailable" {
				var failure *reviewprovider.Error
				if !errors.As(err, &failure) || statusOnly || p.calls != 0 {
					t.Fatal("malformed response was treated as status-only")
				}
				return
			}
			if err != nil || !statusOnly || p.calls != 1 || len(inv.Statuses) != 1 {
				t.Fatalf("missing bounded status fallback: %v %v %+v", err, statusOnly, inv)
			}
			confirmed, changed, checks := confirmRedBranchStatuses(t.Context(), p, "owner/repo", "head", inv, true)
			if p.calls != 2 || changed || checks != nil || len(confirmed.Statuses) != 1 {
				t.Fatalf("incorrect independent status confirmation: changed=%v checks=%+v", changed, checks)
			}
		})
	}
}
