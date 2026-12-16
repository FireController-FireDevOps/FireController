package backuphealth

import "regexp"

// RestoreProof describes a retained result published by the existing restore verifier.
type RestoreProof struct {
	Version           int    `json:"version"`
	InstanceID        string `json:"instance_id"`
	AttemptID         string `json:"attempt_id"`
	CustodyAcquiredAt string `json:"custody_acquired_at"`
	AttemptDeadlineAt string `json:"attempt_deadline_at"`
	ObservedAt        string `json:"observed_at"`
	State             string `json:"state"`
	CompletedAt       string `json:"completed_at,omitempty"`
	LastSuccessAt     string `json:"last_success_at,omitempty"`
	LastAttemptAt     string `json:"last_attempt_at"`
	Reason            string `json:"reason,omitempty"`
	BundleBytes       int64  `json:"bundle_bytes,omitempty"`
}

var invocationPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (p RestoreProof) Valid() bool {
	observed, observedOK := timestamp(p.ObservedAt)
	custody, custodyOK := timestamp(p.CustodyAcquiredAt)
	deadline, deadlineOK := timestamp(p.AttemptDeadlineAt)
	if p.Version != 2 || !instancePattern.MatchString(p.InstanceID) || !invocationPattern.MatchString(p.AttemptID) ||
		!observedOK || !custodyOK || !deadlineOK || observed.Before(custody) || !deadline.After(custody) ||
		p.LastAttemptAt != p.CustodyAcquiredAt || p.BundleBytes < 0 || p.Reason != "" && !reasonPattern.MatchString(p.Reason) {
		return false
	}
	if p.LastSuccessAt != "" {
		success, valid := timestamp(p.LastSuccessAt)
		if !valid || success.After(observed) {
			return false
		}
	}
	switch p.State {
	case "running":
		return p.CompletedAt == ""
	case "failed":
		return p.CompletedAt == p.ObservedAt
	case "succeeded":
		return p.CompletedAt == p.ObservedAt && p.LastSuccessAt == p.CompletedAt
	}
	return false
}
