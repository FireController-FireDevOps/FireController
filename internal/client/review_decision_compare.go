package client

// ReviewSelectionComparison compares observed values from one retained
// project/channel history page. It is not a new planning pass.
type ReviewSelectionComparison struct {
	ProjectID       string                        `json:"project_id"`
	Channel         string                        `json:"channel"`
	PullNumber      int64                         `json:"pull_number"`
	BeforeSequence  int64                         `json:"before_sequence"`
	AfterSequence   int64                         `json:"after_sequence"`
	Before          *ReviewSelectionComparisonRow `json:"before"`
	After           *ReviewSelectionComparisonRow `json:"after"`
	CandidateChange string                        `json:"candidate_change"`
	ChangedFields   []string                      `json:"changed_fields"`
}

// ReviewSelectionComparisonRow exposes only the already decoded, retained
// decision metadata and the chosen pull's candidate, if recorded.
type ReviewSelectionComparisonRow struct {
	Sequence           int64                             `json:"sequence"`
	Phase              string                            `json:"phase"`
	SelectionID        string                            `json:"selection_id,omitempty"`
	Outcome            string                            `json:"outcome"`
	Reason             string                            `json:"reason,omitempty"`
	SelectedPullNumber int64                             `json:"selected_pull_number,omitempty"`
	FirstSeenAt        string                            `json:"first_seen_at"`
	LastSeenAt         string                            `json:"last_seen_at"`
	Occurrences        int64                             `json:"occurrences"`
	Candidate          *ReviewSelectionCandidateDecision `json:"candidate"`
}

// ComparePull compares two exact sequences for one pull in the same decoded
// page. Absence from a partial page means unavailable, not deleted. Candidate
// presence does not imply the scheduler considered every possible candidate.
func (h ReviewSelectionDecisionHistory) ComparePull(pull, before, after int64) (ReviewSelectionComparison, error) {
	if !validPullNumber(pull) || before < 1 || before >= after ||
		h.ProjectID == "" || !oneReviewOf(h.Channel, "cli", "hosted") || len(h.Items) > 100 {
		return ReviewSelectionComparison{}, validation()
	}
	out := ReviewSelectionComparison{
		ProjectID: h.ProjectID, Channel: h.Channel, PullNumber: pull,
		BeforeSequence: before, AfterSequence: after,
		ChangedFields: []string{}, CandidateChange: "comparison_unavailable",
	}
	for _, item := range h.Items {
		switch item.Sequence {
		case before:
			if out.Before != nil {
				return ReviewSelectionComparison{}, invalidResponse()
			}
			out.Before = selectionComparisonRow(item, pull)
		case after:
			if out.After != nil {
				return ReviewSelectionComparison{}, invalidResponse()
			}
			out.After = selectionComparisonRow(item, pull)
		}
	}
	if out.Before == nil || out.After == nil {
		return out, nil
	}
	a, b := out.Before, out.After
	add := func(field string, changed bool) {
		if changed {
			out.ChangedFields = append(out.ChangedFields, field)
		}
	}
	add("phase", a.Phase != b.Phase)
	add("selection_id", a.SelectionID != b.SelectionID)
	add("outcome", a.Outcome != b.Outcome)
	add("reason", a.Reason != b.Reason)
	add("selected_pull_number", a.SelectedPullNumber != b.SelectedPullNumber)
	add("first_seen_at", a.FirstSeenAt != b.FirstSeenAt)
	add("last_seen_at", a.LastSeenAt != b.LastSeenAt)
	add("occurrences", a.Occurrences != b.Occurrences)
	switch {
	case a.Candidate == nil && b.Candidate == nil:
		out.CandidateChange = "not_recorded"
	case a.Candidate == nil:
		out.CandidateChange = "added"
	case b.Candidate == nil:
		out.CandidateChange = "removed"
	default:
		start := len(out.ChangedFields)
		add("candidate.head_sha", a.Candidate.HeadSHA != b.Candidate.HeadSHA)
		add("candidate.outcome", a.Candidate.Outcome != b.Candidate.Outcome)
		add("candidate.reason", a.Candidate.Reason != b.Candidate.Reason)
		add("candidate.blocking_pull_number", a.Candidate.BlockingPullNumber != b.Candidate.BlockingPullNumber)
		out.CandidateChange = "unchanged"
		if len(out.ChangedFields) != start {
			out.CandidateChange = "changed"
		}
	}
	return out, nil
}

func selectionComparisonRow(d ReviewSelectionDecision, pull int64) *ReviewSelectionComparisonRow {
	out := &ReviewSelectionComparisonRow{
		Sequence: d.Sequence, Phase: d.Phase, SelectionID: d.SelectionID, Outcome: d.Outcome, Reason: d.Reason,
		SelectedPullNumber: d.SelectedPullNumber, FirstSeenAt: d.FirstSeenAt, LastSeenAt: d.LastSeenAt,
		Occurrences: d.Occurrences,
	}
	for _, candidate := range d.Candidates {
		if candidate.PullNumber == pull {
			out.Candidate = &candidate
			break
		}
	}
	return out
}
