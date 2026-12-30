package backuphealth

import "time"

// Transfer projects the timestamp of the latest retained complete transfer.
// A finished unchanged attempt is not a transfer, and an older transfer's wall
// clock is not retained once LastAttempt is superseded.
func Transfer(m Mirror, instance string, now time.Time) Row {
	row := Offsite(m, instance, now)
	if row.Reason == "report_unavailable" || m.AttemptState != "complete" || row.LastSuccessAt == "" {
		return row
	}
	snapshot, snapshotOK := timestamp(row.LastSuccessAt)
	attempt, attemptOK := timestamp(row.LastAttemptAt)
	if snapshotOK && attemptOK && !attempt.Before(snapshot) {
		row.LastTransferAt = row.LastAttemptAt
	}
	return row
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
