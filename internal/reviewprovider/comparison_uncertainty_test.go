package reviewprovider

import (
	"strings"
	"testing"
)

func TestComparisonUncertaintyRetainsOnlyCompetingWorkflowScope(t *testing.T) {
	head := strings.Repeat("a", 40)
	first := ActionsHeadRun{
		RepositoryID: 1, Repository: "owner/repo", HeadSHA: head,
		WorkflowID: 10, ID: 100, RunNumber: 1, RunAttempt: 1, CheckSuiteID: 1000,
	}
	next := first
	next.ID, next.RunNumber, next.CheckSuiteID = 101, 2, 1001
	other := first
	other.WorkflowID, other.ID, other.CheckSuiteID = 20, 200, 2000
	one, ok := collectComparisonUncertainty([]ActionsHeadRun{first, other})
	if !ok || len(one) != 0 {
		t.Fatal("a single ordinary run for each workflow became competing evidence")
	}
	affected, ok := collectComparisonUncertainty([]ActionsHeadRun{first, next, other})
	if !ok || len(affected) != 1 || len(affected[0].Runs) != 2 {
		t.Fatal("competing workflow evidence was lost")
	}
	hold := affected[0]
	if !hold.affectsWorkflow(1, "owner/repo", head, 10) || hold.affectsWorkflow(1, "owner/repo", head, 20) ||
		hold.affectsWorkflow(1, "owner/repo", strings.Repeat("b", 40), 10) {
		t.Fatal("hold did not remain scoped to the relevant workflow")
	}
	if hold.Runs[0].ID != first.ID || hold.Runs[1].ID != next.ID {
		t.Fatal("ordinary native run identities were not retained")
	}
}

func TestComparisonUncertaintyIsRetainedForNamedAndStackConsumers(t *testing.T) {
	head := strings.Repeat("a", 40)
	first := ActionsHeadRun{
		RepositoryID: 1, Repository: "owner/repo", HeadSHA: head, Event: "pull_request",
		WorkflowID: 10, ID: 100, RunNumber: 1, RunAttempt: 1, CheckSuiteID: 1000,
	}
	next := first
	next.ID, next.RunNumber, next.CheckSuiteID = 101, 2, 1001
	other := first
	other.WorkflowID, other.ID, other.CheckSuiteID = 20, 200, 2000
	in := ActionsHeadInventory{RepositoryID: 1, Repository: "owner/repo", HeadSHA: head, Runs: []ActionsHeadRun{first, next, other}}
	var ok bool
	in.ComparisonUncertainty, ok = comparisonUncertaintyForInventory(in)
	if !ok || !in.validComparisonUncertainty() || !in.comparisonWorkflowHeld(10) || in.comparisonWorkflowHeld(20) {
		t.Fatal("comparison uncertainty did not remain limited to competing workflow")
	}
	// A historical inventory lacks this new field. It is readable, but a
	// named or stack proof must still consider the competing native runs.
	in.ComparisonUncertainty = nil
	if !in.validComparisonUncertainty() || !in.comparisonWorkflowHeld(10) || in.comparisonWorkflowHeld(20) {
		t.Fatal("missing historical carrier became a current named/stack witness")
	}
}
