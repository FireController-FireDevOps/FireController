package client

// These are runtime health facts, independent of immutable snapshot age.
type ReviewObserverHealth struct {
	State     string `json:"state"`
	StartedAt string `json:"started_at,omitempty"`
}
type ReviewPullObservationHealth struct {
	State            string  `json:"state"`
	CheckedAt        string  `json:"checked_at,omitempty"`
	LastSuccessAt    string  `json:"last_success_at,omitempty"`
	NextCheckAt      string  `json:"next_check_at,omitempty"`
	Error            string  `json:"error,omitempty"`
	CICheckedAt      string  `json:"ci_checked_at,omitempty"`
	CIGateState      *string `json:"ci_gate_state,omitempty"`
	CIGateRef        *string `json:"ci_gate_ref,omitempty"`
	CIError          string  `json:"ci_error,omitempty"`
	CIRequiredChecks int64   `json:"ci_required_checks,omitempty"`
	CIFailedChecks   int64   `json:"ci_failed_checks,omitempty"`
	// CITiming is the clock beside a pending CI result.
	CITiming *ReviewCITiming `json:"ci_timing,omitempty"`
	// CIReviewCheck is "required" when GitHub requires the merge gate on this
	// PR's base branch, and "holding" when every other required check passed.
	CIReviewCheck   string `json:"ci_review_check,omitempty"`
	HostedCheckedAt string `json:"hosted_checked_at,omitempty"`
	HostedError     string `json:"hosted_error,omitempty"`
}

// ReviewCITiming says when CI was queued, or when it started and how long it
// usually takes.
type ReviewCITiming struct {
	QueuedAt       string `json:"queued_at,omitempty"`
	StartedAt      string `json:"started_at,omitempty"`
	TypicalSeconds int64  `json:"typical_seconds,omitempty"`
}

func validCITiming(t *ReviewCITiming) bool {
	if t == nil {
		return true
	}
	if t.StartedAt == "" {
		return controlTime(t.QueuedAt) && t.TypicalSeconds == 0
	}
	return controlTime(t.StartedAt) && t.QueuedAt == "" && t.TypicalSeconds >= 0
}

func validObserverHealth(h *ReviewObserverHealth) bool {
	if h == nil {
		return true
	}
	return oneReviewOf(h.State, "running", "unavailable", "unconfigured") && (h.State == "running" && controlTime(h.StartedAt) || h.State != "running" && h.StartedAt == "")
}
func validPullObservationHealth(h *ReviewPullObservationHealth) bool {
	if h == nil {
		return true
	}
	if !oneReviewOf(h.State, "not_enrolled", "unavailable", "waiting", "current", "comparison_changed", "overdue", "retrying") {
		return false
	}
	if h.CIRequiredChecks < 0 || h.CIFailedChecks < 0 {
		return false
	}
	// Final-target CI observations are one optional pair, not a merge verdict.
	if (h.CIGateRef == nil) != (h.CIGateState == nil) {
		return false
	}
	if h.CIGateRef != nil && (!cleanText(*h.CIGateRef, 256) || !oneReviewOf(*h.CIGateState, "unknown", "pending", "success", "failure", "not_required")) {
		return false
	}
	for _, s := range []string{h.CheckedAt, h.LastSuccessAt, h.NextCheckAt, h.CICheckedAt, h.HostedCheckedAt} {
		if s != "" && !controlTime(s) {
			return false
		}
	}
	if !validCITiming(h.CITiming) || !oneReviewOf(h.CIReviewCheck, "", "required", "holding") {
		return false
	}
	for _, s := range []string{h.Error, h.CIError, h.HostedError} {
		if s != "" && !validExecutionIdentifier(s) {
			return false
		}
	}
	return (h.State != "current" && h.State != "comparison_changed" || h.LastSuccessAt != "") && (h.State != "retrying" || h.Error != "")
}
