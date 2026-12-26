package reviews

// MergeStatus projects GitHub's observed merge state for the browser. Required
// CI is separate; this is not a merge action or controller review verdict.
type MergeStatus struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
	// AutoMerge is present while GitHub's auto-merge is enabled.
	AutoMerge         *PullAutoMerge `json:"auto_merge,omitempty"`
	UnavailableAction string         `json:"unavailable_action,omitempty"`
	// MergeRequest is a Merge press waiting for the merge gate, or why the
	// last one was dropped.
	MergeRequest *MergeRequest `json:"merge_request,omitempty"`
}

func mergeStatus(p PullSummary) *MergeStatus {
	status := githubMergeStatus(p)
	if status != nil && p.State == "open" {
		status.AutoMerge = p.autoMerge
		status.UnavailableAction = p.unavailableMergeAction
		status.MergeRequest = p.mergeRequest
		// GitHub's stored state is from before the recheck, or only says that
		// the gate's own check is missing. A known problem keeps its label.
		switch status.Reason {
		case "github_clean", "github_blocked", "github_unstable", "github_has_hooks", "merge_state_unknown":
			if p.mergeRechecking {
				status.State, status.Reason = "pending", "gate_rechecking"
			}
		}
	}
	return status
}

func githubMergeStatus(p PullSummary) *MergeStatus {
	if p.State == "merged" || p.State == "closed" {
		return nil
	}
	result := func(state, reason string) *MergeStatus { return &MergeStatus{State: state, Reason: reason} }
	if p.State != "open" {
		return result("unknown", "pull_state_unknown")
	}
	if p.IsDraft != nil && *p.IsDraft {
		return result("blocked", "draft")
	}
	switch p.mergeStateStatus {
	case "CLEAN":
		return result("ready", "github_clean")
	case "BLOCKED":
		return result("blocked", "github_blocked")
	case "BEHIND":
		return result("blocked", "github_behind")
	case "DIRTY":
		return result("blocked", "github_dirty")
	case "DRAFT":
		return result("blocked", "github_draft")
	case "UNSTABLE":
		return result("pending", "github_unstable")
	case "HAS_HOOKS":
		return result("pending", "github_has_hooks")
	}
	return result("unknown", "merge_state_unknown")
}

func includeMergeStatus(items []PullSummary) {
	for i := range items {
		items[i].MergeStatus, items[i].ClosedAt = mergeStatus(items[i]), items[i].closedAt
	}
}
