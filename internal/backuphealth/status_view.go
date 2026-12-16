package backuphealth

import "time"

// StatusView is a redacted view of retained evidence only. A successful local
// or offsite operation is not a guarantee that its bytes are usable today.
type StatusView struct {
	Version   int              `json:"version"`
	CheckedAt string           `json:"checked_at"`
	Local     Row              `json:"local"`
	Offsite   []TransferStatus `json:"offsite"`
	Restore   Row              `json:"restore"`
}

type TransferStatus struct {
	Row
	LastTransferAt string `json:"last_transfer_at,omitempty"`
}

// Transfer projects the timestamp of the latest retained complete transfer.
// A finished unchanged attempt is not a transfer, and an older transfer's wall
// clock is not retained once LastAttempt is superseded.
func Transfer(m Mirror, instance string, now time.Time) TransferStatus {
	row := Offsite(m, instance, now)
	result := TransferStatus{Row: row}
	if row.Reason == "report_unavailable" || m.AttemptState != "complete" || row.LastSuccessAt == "" {
		return result
	}
	snapshot, snapshotOK := timestamp(row.LastSuccessAt)
	attempt, attemptOK := timestamp(row.LastAttemptAt)
	if snapshotOK && attemptOK && !attempt.Before(snapshot) {
		result.LastTransferAt = row.LastAttemptAt
	}
	return result
}

// Restore reports the last retained verifier success and independent current
// attempt state. It never reads an archive or requests a restore.
func Restore(p RestoreProof, instance string, now time.Time) Row {
	row := Row{State: "unknown", Reason: "restore_proof_unavailable"}
	if !p.Valid() || p.InstanceID != instance {
		return row
	}
	observed, _ := timestamp(p.ObservedAt)
	if observed.After(now) {
		return row
	}
	row.LastSuccessAt, row.LastAttemptAt = p.LastSuccessAt, p.LastAttemptAt
	switch p.State {
	case "succeeded":
		row.State, row.Reason = "healthy", ""
	case "failed":
		row.State, row.Reason = "failed", "last_attempt_failed"
	case "running":
		deadline, _ := timestamp(p.AttemptDeadlineAt)
		if now.Before(deadline) {
			row.State, row.Reason = "running", ""
		} else {
			row.Reason = "attempt_stale"
		}
	}
	return row
}
