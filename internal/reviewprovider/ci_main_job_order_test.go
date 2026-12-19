package reviewprovider

import (
	"net/http"
	"testing"
)

type ciMainOrderRoundTrip func(*http.Request) (*http.Response, error)

func (f ciMainOrderRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCIFailureHistoryKeepsFinalAttemptSlotAheadOfNamedProgress(t *testing.T) {
	f := ciSkippedRunFixtureTransport(t, "skip", true)
	target := ciObservationTarget()
	gate, err := f.g.ObserveCIGate(t.Context(), target, "main")
	if err != nil || gate.Actions == nil || gate.State != "pending" || len(gate.Attempts) > 30 {
		t.Fatalf("invalid initial gate fixture: %v %v", gate.State, err)
	}
	// Two slots: one for the newest skipped run and one shared final slot.
	gate.Attempts = append(gate.Attempts, make([]ActionsAttempt, 30-len(gate.Attempts))...)
	got, failures, err := f.g.collectCIWorkflowAttention(t.Context(), target, gate, map[int64]bool{31: true}, nil, nil)
	older := actionsRunsPath + "/60/attempts/1/jobs"
	newer := actionsRunsPath + "/61/attempts/1/jobs"
	if err != nil || len(failures) != 1 || failures[0].RunID != 60 || !CIWorkflowFailureApplies(got, failures[0]) ||
		f.counts[older] != 1 || f.counts[newer] != 1 || len(got.Attempts)+len(got.WorkflowAttempts) != 32 || got.State != "pending" {
		t.Fatalf("failure evidence did not get the shared final slot: %v %v %v", failures, err, f.counts)
	}

	// Project a different ordinary named run without giving it a new slot.
	// Use the same exact inventory directly so this test controls attempt reads.
	main := latestActionsRun(71, 40, 1)
	main.HeadSHA, main.Status, main.Conclusion = got.Actions.HeadSHA, "in_progress", ""
	inventory := *got.Actions
	inventory.Runs = append(append([]ActionsHeadRun(nil), inventory.Runs...), main)
	got.Actions, target.HeadSHA = &inventory, inventory.HeadSHA
	retained := append(append([]ActionsAttempt(nil), got.Attempts...), got.WorkflowAttempts...)
	rows, _, after, err := f.g.collectCurrentCIMainJobs(t.Context(), got, target, []CIMainJobSelector{{WorkflowID: 40, Name: "Requested"}}, retained)
	if err != nil || len(rows) != 1 || rows[0].Status != "not_observed" || rows[0].RunID != main.ID ||
		len(after) != 32 || f.counts[actionsRunsPath+"/71/attempts/1/jobs"] != 0 {
		t.Fatalf("named progress spent another slot or inferred a job: %v %v", rows, err)
	}
}
