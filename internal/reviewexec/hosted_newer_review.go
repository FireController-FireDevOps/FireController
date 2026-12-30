package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const HostedEndedWithoutResultReason = "hosted_ended_without_result"

// hostedLateResultEligible matches lateHostedResultSQL.
func hostedLateResultEligible(state, reason string) bool {
	return state == "cancelled" && (reason == "operator_abandoned_pending" || reason == HostedEndedWithoutResultReason) ||
		state == "failed" && reason == HostedSupersededReason
}

// HostedReviewPublication identifies a complete, imported CodeRabbit result.
// Native publications also retain their exact request time.
type HostedReviewPublication struct {
	ID, HeadSHA              string
	RequestedAt, PublishedAt time.Time
}

func newerHostedPublications(ctx context.Context, tx *sql.Tx, a Attempt, oldStart time.Time) ([]HostedReviewPublication, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.head_sha,r.started_at,r.finished_at,r.source
 FROM review_current_runs c
 JOIN review_run_memberships m ON m.project_id=c.project_id AND m.id=c.id AND m.start_revision=c.start_revision
 JOIN review_run_versions r ON r.project_id=m.project_id AND r.id=m.id AND r.version_revision=m.version_revision
 JOIN projects p ON p.id=c.project_id
 LEFT JOIN review_execution_evidence e ON r.source='native-executor' AND e.id=r.source_run_id AND e.project_id=r.project_id
 WHERE c.project_id=? AND p.github_repository_id=? AND c.pull_number=? AND r.channel='hosted'
 AND r.outcome='completed' AND r.attributable=1 AND r.complete=1 AND r.reviewer COLLATE NOCASE='coderabbit'
 AND ((r.source='native-executor' AND e.attempt_id<>? AND json_type(e.body_json,'$.capture.hosted')='object')
 OR r.source='github-hosted-observer' AND r.started_at=r.finished_at)
 AND r.finished_at>=?
 ORDER BY r.finished_at DESC,r.id LIMIT 8`,
		a.ProjectID, a.Anchor.RepositoryID, a.Anchor.PullNumber, a.ID, strings.TrimSuffix(oldStart.Format(time.RFC3339), "Z"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var publications []HostedReviewPublication
	for rows.Next() {
		var v HostedReviewPublication
		var start, finish, source string
		if err := rows.Scan(&v.ID, &v.HeadSHA, &start, &finish, &source); err != nil {
			return nil, err
		}
		var ok bool
		if v.PublishedAt, ok = hostedObservationTime(finish); !ok || !v.PublishedAt.After(oldStart) {
			continue
		}
		if source == "native-executor" {
			if v.RequestedAt, ok = hostedObservationTime(start); !ok || !v.RequestedAt.After(oldStart) || v.RequestedAt.After(v.PublishedAt) {
				continue
			}
		}
		publications = append(publications, v)
	}
	return publications, rows.Err()
}

func (e *Engine) NewerHostedPublications(ctx context.Context, a Attempt, oldStart time.Time) ([]HostedReviewPublication, error) {
	if a.Anchor == nil || oldStart.IsZero() {
		return nil, invalid()
	}
	var publications []HostedReviewPublication
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		publications, err = newerHostedPublications(ctx, tx, a, oldStart)
		return err
	})
	return publications, err
}

// SettleHostedAfterNewerReview keeps the old attempt eligible for an eventual
// publication. For a pending attempt, the marker and lane release are atomic.
func (e *Engine) SettleHostedAfterNewerReview(ctx context.Context, a Attempt, old ActivityEvidence, publication HostedReviewPublication, success reviewprovider.HostedActivity) error {
	oldStart, ok := hostedObservationTime(old.CheckStartedAt)
	if a.Anchor == nil || old.CheckRunID <= 0 || !ok || !HostedNewerCheckMatches(old.CheckRunID, oldStart, publication, success) {
		return invalid()
	}
	guard := func(ctx context.Context, tx *sql.Tx, current Attempt, op Operation) error {
		if current.Anchor == nil || *current.Anchor != *a.Anchor || current.ExternalID != a.ExternalID ||
			op.Channel != "hosted" || op.AttemptID != current.ID || op.State != current.State || op.PullNumber != a.Anchor.PullNumber {
			return conflict()
		}
		retained, err := readAttemptActivity(ctx, tx, op, current.ExternalID)
		if err != nil {
			return err
		}
		if retained == nil || retained.CheckRunID != old.CheckRunID || retained.CheckStartedAt != old.CheckStartedAt ||
			retained.CheckFinishedAt != "" || retained.PublicationRetained || retained.EndedWithoutResultAt != "" {
			return conflict()
		}
		var originalEvidence bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_execution_evidence WHERE attempt_id=?)`, a.ID).Scan(&originalEvidence); err != nil {
			return err
		}
		if originalEvidence {
			return conflict()
		}
		publications, err := newerHostedPublications(ctx, tx, current, oldStart)
		if err != nil {
			return err
		}
		for _, v := range publications {
			if v != publication {
				continue
			}
			retained.EndedWithoutResultAt = success.CompletedAt.UTC().Format(time.RFC3339Nano)
			body, err := json.Marshal(retained)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE review_activity_evidence SET body_json=? WHERE attempt_id=? AND project_id=?`, string(body), a.ID, a.ProjectID); err != nil {
				return err
			}
			return core.AppendEvent(ctx, tx, core.Scope{ProjectID: a.ProjectID, PrincipalID: op.ActorID, WorkerID: op.WorkerID}, "review.activity_observed", a.ID, 4, struct{}{})
		}
		return conflict()
	}
	if a.State != "cancelled" {
		_, err := e.advanceGuarded(ctx, a.ProjectID, a.ID, a.Revision, "cancelled", HostedEndedWithoutResultReason, a.ExternalID, nil, guard)
		return err
	}
	return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		current, err := readAttempt(ctx, tx, a.ProjectID, a.ID)
		if err != nil {
			return err
		}
		op, err := readOperationBase(ctx, tx, a.ProjectID, current.OperationID)
		if err != nil {
			return err
		}
		if current.Revision != a.Revision || op.State != "cancelled" || op.Reason != "operator_abandoned_pending" {
			return conflict()
		}
		return guard(ctx, tx, current, op)
	})
}

// A native trigger provides the lower bound for its own check. External
// publications must fall within the lifetime of the unique matching check.
func HostedNewerCheckMatches(oldID int64, oldStart time.Time, publication HostedReviewPublication, check reviewprovider.HostedActivity) bool {
	return check.SourceID > 0 && check.SourceID != oldID && check.State == "idle" && check.CheckStatus == "completed" && check.Conclusion == "success" &&
		check.StartedAt.After(oldStart) && !check.StartedAt.Before(publication.RequestedAt) &&
		!check.StartedAt.After(publication.PublishedAt) && !check.CompletedAt.Before(check.StartedAt) &&
		!check.CompletedAt.After(check.ObservedAt) && (!publication.RequestedAt.IsZero() || !check.CompletedAt.Before(publication.PublishedAt))
}

// EndedHostedCheckIDs returns the exact stale checks that the current pull's
// admission guard can disregard. Checks of other attempts remain visible to it.
func (e *Engine) EndedHostedCheckIDs(ctx context.Context, project string, plan SourcePlan) ([]int64, error) {
	var ids []int64
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT e.body_json,a.id,a.external_id
 FROM review_operations o INDEXED BY review_round_operations_scope
 JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.project_id=o.project_id AND a.operation_id=o.id
 JOIN review_activity_evidence e ON e.attempt_id=a.id AND e.project_id=o.project_id
 JOIN projects p ON p.id=o.project_id
 WHERE o.project_id=? AND p.github_repository_id=? AND o.pull_number=? AND o.head_sha=? AND o.channel='hosted'
 AND o.state='cancelled' AND a.state=o.state AND o.reason IN ('operator_abandoned_pending','hosted_ended_without_result')
 AND json_extract(e.body_json,'$.ended_without_result_at') IS NOT NULL`, project, plan.Repository.ID, plan.Pull.Number, plan.Pull.HeadSHA)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var body, attemptID, trigger string
			if err := rows.Scan(&body, &attemptID, &trigger); err != nil {
				return err
			}
			var evidence ActivityEvidence
			if !decodeActivityEvidence(body, &evidence) || !validActivityEvidence(evidence) || !HostedActivityKind(evidence.Kind) ||
				evidence.AttemptID != attemptID || evidence.HeadSHA != plan.Pull.HeadSHA || evidence.TriggerID != trigger {
				return hostedObservationUnavailable()
			}
			ids = append(ids, evidence.CheckRunID)
		}
		return rows.Err()
	})
	return ids, err
}
