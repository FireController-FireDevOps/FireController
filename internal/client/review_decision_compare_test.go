package client

import (
	"reflect"
	"strings"
	"testing"
)

func TestSelectionComparisonPreservesOnlyRecordedPullAndStableChanges(t *testing.T) {
	old := ReviewSelectionCandidateDecision{PullNumber: 7, HeadSHA: strings.Repeat("a", 40), Outcome: "held", Reason: "parent_moved", BlockingPullNumber: 4}
	current := ReviewSelectionCandidateDecision{PullNumber: 7, HeadSHA: strings.Repeat("b", 40), Outcome: "eligible"}
	h := ReviewSelectionDecisionHistory{ProjectID: "project", Channel: "cli", Items: []ReviewSelectionDecision{
		{Sequence: 14, Phase: "automatic_plan", Outcome: "planned", FirstSeenAt: "2026-12-20T09:00:00Z", LastSeenAt: "2026-12-20T09:05:00Z", Occurrences: 2,
			Candidates: []ReviewSelectionCandidateDecision{current, {PullNumber: 8, Outcome: "held"}}},
		{Sequence: 12, Phase: "automatic_plan", Outcome: "planned", FirstSeenAt: "2026-12-20T08:00:00Z", LastSeenAt: "2026-12-20T08:00:00Z", Occurrences: 1,
			Candidates: []ReviewSelectionCandidateDecision{old}},
	}}
	result, err := h.ComparePull(7, 12, 14)
	if err != nil || result.ProjectID != "project" || result.Channel != "cli" || result.CandidateChange != "changed" ||
		result.Before == nil || result.After == nil || result.Before.Candidate == nil || result.After.Candidate == nil ||
		*result.Before.Candidate != old || *result.After.Candidate != current {
		t.Fatalf("unexpected comparison: %+v; %v", result, err)
	}
	want := []string{"first_seen_at", "last_seen_at", "occurrences", "candidate.head_sha", "candidate.outcome", "candidate.reason", "candidate.blocking_pull_number"}
	if !reflect.DeepEqual(result.ChangedFields, want) {
		t.Fatalf("changed fields = %v, want %v", result.ChangedFields, want)
	}
	result.After.Candidate.Reason = "fixture_mutation"
	if h.Items[0].Candidates[0] != current {
		t.Fatal("comparison mutated the retained source")
	}
}

func TestSelectionComparisonDoesNotInferCandidateChangesFromMissingDecisions(t *testing.T) {
	h := ReviewSelectionDecisionHistory{ProjectID: "project", Channel: "hosted", HasMore: true, Items: []ReviewSelectionDecision{
		{Sequence: 14, Candidates: []ReviewSelectionCandidateDecision{{PullNumber: 5, Outcome: "eligible"}}},
		{Sequence: 12, Candidates: []ReviewSelectionCandidateDecision{{PullNumber: 6, Outcome: "held"}}},
	}}
	for _, tc := range []struct {
		pull, before int64
		change       string
		present      bool
	}{
		{5, 11, "comparison_unavailable", false},
		{5, 12, "added", true},
		{6, 12, "removed", true},
		{7, 12, "not_recorded", true},
	} {
		got, err := h.ComparePull(tc.pull, tc.before, 14)
		if err != nil || (got.Before != nil) != tc.present || got.After == nil ||
			got.CandidateChange != tc.change || got.ChangedFields == nil || len(got.ChangedFields) != 0 {
			t.Fatalf("pull %d before %d: %+v; %v", tc.pull, tc.before, got, err)
		}
	}
	if _, err := h.ComparePull(5, 14, 12); err == nil {
		t.Fatal("accepted reversed sequences")
	}
}
