package reviewexec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"
)

// The estimate is a read-only scheduling hint, never an allowance receipt.
// Bound repeated lookups even when an unusually large provider pool is reported.
const (
	cliEstimateMaxCohort      = 16
	cliEstimateReadBudget     = 25 * time.Millisecond
	cliEstimateCaptureBytes   = 256 << 10
	cliEstimateAggregateBytes = 1 << 20
)

type cliQuotaRun struct {
	observed, started, finished time.Time
	remaining                   int64
}

func cliQuotaEstimate(ended, observed time.Time, window time.Duration, limit int64, cohort []cliQuotaRun) time.Time {
	if limit < 1 || limit > cliEstimateMaxCohort || int64(len(cohort)) != limit || window <= 0 || window > 24*time.Hour || observed.IsZero() || ended.Before(observed) || ended.Sub(observed) > time.Minute {
		return time.Time{}
	}
	slices.SortFunc(cohort, func(a, b cliQuotaRun) int { return a.started.Compare(b.started) })
	previous := observed.Add(-window)
	for i, run := range cohort {
		if run.remaining != limit-int64(i) || !run.observed.After(previous) || run.started.Before(run.observed) || run.finished.Before(run.started) || !run.finished.Before(observed) {
			return time.Time{}
		}
		previous = run.finished
	}
	// Provider debit time is unknown within the positively completed review.
	// Waiting through its finish plus the window is more conservative than using
	// an OS spawn timestamp as though it were the provider's accounting clock.
	next := cohort[0].finished.Add(window)
	return maxCLIEstimateMinimum(next, ended)
}

func maxCLIEstimateMinimum(next, ended time.Time) time.Time {
	if floor := ended.Add(time.Minute); next.Before(floor) {
		next = floor
	}
	if !next.Before(ended.Add(cliExhaustionRecheckInterval)) {
		return time.Time{}
	}
	return next
}

type cliQuotaAdmission struct {
	project, operation, attempt, admitted string
}

func retainedCLIQuotaEstimate(ctx context.Context, q EvidenceQuery, exhausted cliAllowanceRecord, ended time.Time) time.Time {
	ctx, cancel := context.WithTimeout(ctx, cliEstimateReadBudget)
	defer cancel()
	in := exhausted.Observation
	limit := in.Limit
	if in.Remaining != 0 || limit < 1 || limit > cliEstimateMaxCohort {
		return time.Time{}
	}
	observed := mustWaitTime(in.ObservedAt)
	window := time.Duration(in.RollingWindowMS) * time.Millisecond
	cutoff := observed.Add(-window)
	// Include unsuccessful or unfinished siblings. A preflight that never made
	// it to admission is not usage; an admission with ambiguous fate is.
	rows, err := q.QueryContext(ctx, `SELECT a.project_id,a.operation_id,a.id,t.created_at
 FROM review_execution_transitions t
 JOIN review_execution_attempts a ON a.id=t.attempt_id
 JOIN review_operations o ON o.id=a.operation_id AND o.project_id=a.project_id
 JOIN review_execution_transitions last ON last.attempt_id=a.id AND last.revision=a.revision
 WHERE t.state='active' AND t.reason='admitted' AND o.channel='cli' AND a.provider=? AND a.account=?
 AND (rtrim(t.created_at,'Z')>=rtrim(?,'Z') OR rtrim(last.created_at,'Z')>=rtrim(?,'Z') OR a.state IN ('active','uncertain'))
 LIMIT ?`, exhausted.Provider, exhausted.Account, cutoff.Format(time.RFC3339Nano), cutoff.Format(time.RFC3339Nano), limit+1)
	if err != nil {
		return time.Time{}
	}
	defer rows.Close()
	admits := make([]cliQuotaAdmission, 0, limit)
	for rows.Next() {
		var a cliQuotaAdmission
		if rows.Scan(&a.project, &a.operation, &a.attempt, &a.admitted) != nil {
			return time.Time{}
		}
		admits = append(admits, a)
	}
	if rows.Close() != nil || rows.Err() != nil || int64(len(admits)) != limit {
		return time.Time{}
	}
	cohort := make([]cliQuotaRun, 0, limit)
	seen := make(map[string]bool, len(admits))
	remainingBytes := cliEstimateAggregateBytes
	for _, entry := range admits {
		a, err := readAttempt(ctx, q, entry.project, entry.attempt)
		if err != nil || a.State != "completed" || a.Anchor == nil || a.Provider != exhausted.Provider || a.Account != exhausted.Account || a.Anchor.RepositoryID != in.Anchor.RepositoryID || a.Anchor.Repository != in.Anchor.Repository {
			return time.Time{}
		}
		o, err := readOperationBase(ctx, q, entry.project, entry.operation)
		if err != nil || o.AttemptID != a.ID || o.State != "completed" || o.CapabilityFingerprint != exhausted.CapabilityFingerprint {
			return time.Time{}
		}
		proof, err := readCLIAllowanceRecord(ctx, q, o, a)
		if err != nil || proof.Observation.Limit != limit || proof.Observation.RollingWindowMS != in.RollingWindowMS {
			return time.Time{}
		}
		activity, err := readAttemptActivity(ctx, q, o, "")
		if err != nil || activity == nil || activity.Kind != "cli_process_spawned" || !activityAfterBoundary(*activity, entry.admitted) {
			return time.Time{}
		}
		var body, fingerprint, evidenceID string
		err = q.QueryRowContext(ctx, `SELECT id,body_json,fingerprint FROM review_execution_evidence WHERE attempt_id=? AND operation_id=? AND project_id=? AND length(CAST(body_json AS BLOB))<=?`, a.ID, o.ID, o.ProjectID, min(remainingBytes, cliEstimateCaptureBytes)).Scan(&evidenceID, &body, &fingerprint)
		var ev ReviewEvidence
		if err != nil || json.Unmarshal([]byte(body), &ev) != nil || ev.ID != evidenceID || ev.ProjectID != o.ProjectID || ev.OperationID != o.ID || ev.AttemptID != a.ID || ev.CapabilityFingerprint != o.CapabilityFingerprint || ev.Anchor != *a.Anchor || ev.Capture.ExpectedAnchor != ev.Anchor || ev.Recovery != nil || validateReviewEvidence(ev.Capture) != nil || ev.Capture.Hosted != nil || !ev.Capture.Review.Complete || ev.Capture.Review.Outcome != "completed" || seen[ev.Capture.CaptureID] {
			return time.Time{}
		}
		remainingBytes -= len(body)
		// The normal evidence fingerprint covers the canonical capture input.
		raw, err := json.Marshal(ev.Capture)
		digest := sha256.Sum256(raw)
		if err != nil || hex.EncodeToString(digest[:]) != fingerprint {
			return time.Time{}
		}
		seen[ev.Capture.CaptureID] = true
		preflight, ok := attemptRecordedTime(proof.Observation.ObservedAt)
		admitted, admittedOK := attemptRecordedTime(entry.admitted)
		spawned, spawnedOK := attemptRecordedTime(activity.ProcessStartedAt)
		captureStart, startOK := attemptRecordedTime(ev.Capture.StartedAt)
		finish, finishOK := attemptRecordedTime(ev.Capture.FinishedAt)
		if !ok || !admittedOK || !spawnedOK || !startOK || !finishOK || admitted.Before(preflight) || captureStart.Before(admitted) || spawned.Before(captureStart) || finish.Before(spawned) {
			return time.Time{}
		}
		cohort = append(cohort, cliQuotaRun{observed: preflight, started: spawned, finished: finish, remaining: proof.Observation.Remaining})
	}
	if ctx.Err() != nil {
		return time.Time{}
	}
	return cliQuotaEstimate(ended, observed, window, limit, cohort)
}
