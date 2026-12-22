package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

const automaticLocalReadHold = "local_read_unavailable"

// Both live retry admission and retained history use the same bounded reasons.
var automaticSourceHoldReasons = [...]string{
	"selection_budget_exhausted",
	"source_budget_exhausted",
	"source_fetch_timeout",
	"source_provider_unavailable",
	"source_rate_limited",
	automaticLocalReadHold,
}

// automaticSourceRetryDelay is the wait before a held selection's next retry
// on unusedPreparationRetrySchedule, or false once its retries are used up.
// The retained revision is the count: an ordinary failure is revision 3 and
// each requeue, claim and failure adds three. A restart or a busy store in
// between uses some of it, never refills it, and backup and restore keep it.
func automaticSourceRetryDelay(revision int64) (time.Duration, bool) {
	if revision < 3 || (revision-3)/3 >= int64(len(unusedPreparationRetrySchedule)) {
		return 0, false
	}
	return unusedPreparationRetrySchedule[(revision-3)/3], true
}

func transientAutomaticSourceHold(r Run) bool {
	if _, left := automaticSourceRetryDelay(r.Revision); !left || !validChannel(r.Channel) || r.State != "held" || r.OperationID != "" {
		return false
	}
	return slices.Contains(automaticSourceHoldReasons[:], r.Reason)
}

// This read-only check is shared by preflight and writer revalidation.
func (e *Engine) automaticSourceRetryCandidate(ctx context.Context, tx *sql.Tx, project, basis string, schedulingRevision int64, now time.Time, channel string) (*Run, error) {
	if !validChannel(channel) {
		return nil, schedulingUnavailable()
	}
	current, err := readScheduling(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	hostedBasis, cliBasis, err := schedulingBasisRevisions(ctx, tx, current)
	if err != nil {
		return nil, err
	}
	channelBasis := hostedBasis
	if channel == "cli" {
		channelBasis = cliBasis
	}
	var id string
	err = tx.QueryRowContext(ctx, `WITH matching AS (
		SELECT selection_id,scheduling_revision FROM review_automatic_selections WHERE project_id=?1 AND basis_sha256=?5
		UNION SELECT selection_id,scheduling_revision FROM review_automatic_selections INDEXED BY review_automatic_selections_settled WHERE project_id=?1 AND settled_basis_sha256=?5)
		SELECT s.id FROM matching a CROSS JOIN review_selections s ON s.id=a.selection_id WHERE s.project_id=?1 AND s.channel=?2 AND s.state='held' AND s.operation_id IS NULL AND s.revision>=3 AND a.scheduling_revision BETWEEN ?3 AND ?4 ORDER BY s.created_at DESC,s.id LIMIT 1`, project, channel, channelBasis, current.Revision, basis).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := readRun(ctx, tx, project, id)
	if err != nil {
		return nil, err
	}
	if !transientAutomaticSourceHold(r) {
		return nil, nil
	}
	updated, err := time.Parse(time.RFC3339Nano, r.UpdatedAt)
	if err != nil {
		return nil, runUnavailable()
	}
	if delay, _ := automaticSourceRetryDelay(r.Revision); now.Before(updated.Add(delay)) {
		return nil, nil
	}
	if r.Reason == automaticLocalReadHold {
		// Malformed retained rows can share this reason when quarantined.
		// Only a completed, journaled read hold can authorize retry.
		proven, err := automaticSourceRetryHistory(ctx, tx, r)
		if err != nil || !proven {
			return nil, err
		}
	}
	superseded, err := automaticSourceSuperseded(ctx, tx, r)
	if err != nil || superseded {
		return nil, err
	}
	_, _, reason, err := e.runBinding(ctx, tx, r)
	if err != nil || reason != "" {
		return nil, err
	}
	return &r, nil
}

// Recheck recovery fences during every admission snapshot, including after
// source I/O. Interrupted initial reads retain ordinary authorization continuity.
// Completed source holds require the accepted channel basis to remain unchanged even
// after further interrupted reads; incomplete transition evidence is conservative.
func automaticSourceRecoveryFence(ctx context.Context, tx *sql.Tx, r Run) (string, error) {
	if !validChannel(r.Channel) || r.Revision < 4 {
		return "", nil
	}
	var accepted, current int64
	err := tx.QueryRowContext(ctx, `SELECT a.scheduling_revision,s.revision FROM review_automatic_selections a JOIN review_scheduling s ON s.project_id=a.project_id WHERE a.project_id=? AND a.selection_id=?`, r.ProjectID, r.ID).Scan(&accepted, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if accepted != current {
		initial, err := automaticSourceInitialRead(ctx, tx, r)
		if err != nil {
			return "", err
		}
		if !initial {
			complete, err := automaticSourceRetryHistory(ctx, tx, r)
			if err != nil {
				return "", err
			}
			if !complete {
				return "automation_authorization_changed", nil
			}
			settings, err := readScheduling(ctx, tx, r.ProjectID)
			if err != nil {
				return "", err
			}
			hostedBasis, cliBasis, err := schedulingBasisRevisions(ctx, tx, settings)
			if err != nil {
				return "", err
			}
			channelBasis := hostedBasis
			if r.Channel == "cli" {
				channelBasis = cliBasis
			}
			if accepted < channelBasis || accepted > current {
				return "automation_authorization_changed", nil
			}
		}
	}
	superseded, err := automaticSourceSuperseded(ctx, tx, r)
	if err != nil {
		return "", err
	}
	if superseded {
		return "selection_superseded", nil
	}
	return "", nil
}

// A revision alone cannot distinguish restart recovery from a completed hold.
// Prove the queued revision one was first claimed, then alternate unfinished
// claims and requeues before relaxing the initial-read exception. A held event (whatever its reason), missing/duplicate
// revision or malformed payload requires the channel-basis fence. Aggregate in SQL rather than
// copying an unbounded event history into each admission snapshot.
func automaticSourceInitialRead(ctx context.Context, tx *sql.Tx, r Run) (bool, error) {
	var count, distinct, first, last, invalid int64
	err := tx.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT revision),COALESCE(min(revision),0),COALESCE(max(revision),0),COALESCE(sum(
 CASE WHEN typeof(revision)='integer' AND json_valid(payload_json) THEN
  CASE WHEN json_extract(payload_json,'$.state')=CASE WHEN revision%2=0 THEN 'selecting' ELSE 'queued' END
   AND json_extract(payload_json,'$.reason')='' THEN 0 ELSE 1 END
 ELSE 1 END),0)
 FROM events WHERE project_id=? AND resource_id=? AND event_type='review.selection_updated' AND revision BETWEEN 2 AND ?`, r.ProjectID, r.ID, r.Revision).Scan(&count, &distinct, &first, &last, &invalid)
	if err != nil {
		return false, err
	}
	return count == r.Revision-1 && distinct == count && first == 2 && last == r.Revision && invalid == 0, nil
}

// A retained source retry may cross unrelated channel changes only with complete,
// well-formed transition history. An arbitrary held event is not retry authority.
// The completed-hold retry budget is enforced when requeuing that hold, not
// while resuming its already-authorized read after further interruptions.
func automaticSourceRetryHistory(ctx context.Context, tx *sql.Tx, r Run) (bool, error) {
	if r.Revision < 3 {
		return false, nil
	}
	var count, distinct, first, last, invalid, holds, currentHold int64
	err := tx.QueryRowContext(ctx, `
WITH retained AS (
 SELECT revision, payload_json, lag(CASE WHEN json_valid(payload_json) THEN json_extract(payload_json,'$.state') END)
  OVER (ORDER BY revision) AS predecessor
 FROM events WHERE project_id=?1 AND resource_id=?2 AND event_type='review.selection_updated' AND revision BETWEEN 2 AND ?3
)
SELECT count(*),count(DISTINCT revision),COALESCE(min(revision),0),COALESCE(max(revision),0),COALESCE(sum(
 CASE WHEN typeof(revision)='integer' AND json_valid(payload_json) THEN
  CASE WHEN json_extract(payload_json,'$.state')='selecting' AND json_extract(payload_json,'$.reason')='' THEN 0
   WHEN json_extract(payload_json,'$.state')='queued' AND json_extract(payload_json,'$.reason')=''
    AND predecessor IN ('selecting','held') THEN 0
   WHEN predecessor='selecting' AND json_extract(payload_json,'$.state')='held' AND json_extract(payload_json,'$.reason') IN (SELECT value FROM json_each(?4)) THEN 0 ELSE 1 END
 ELSE 1 END),0),COALESCE(sum(CASE WHEN json_valid(payload_json) THEN CASE WHEN json_extract(payload_json,'$.state')='held' THEN 1 ELSE 0 END ELSE 0 END),0),COALESCE(sum(CASE WHEN json_valid(payload_json) THEN CASE WHEN revision=?3 AND json_extract(payload_json,'$.state')='held' AND json_extract(payload_json,'$.reason')=?5 THEN 1 ELSE 0 END ELSE 0 END),0)
 FROM retained`, r.ProjectID, r.ID, r.Revision, encoded(automaticSourceHoldReasons), r.Reason).Scan(&count, &distinct, &first, &last, &invalid, &holds, &currentHold)
	if err != nil {
		return false, err
	}
	return count == r.Revision-1 && distinct == count && first == 2 && last == r.Revision && invalid == 0 && holds >= 1 && (r.State != "held" || currentHold == 1), nil
}

func automaticSourceSuperseded(ctx context.Context, tx *sql.Tx, r Run) (bool, error) {
	// Any later or simultaneous same-channel intent supersedes this recovery, even if
	// that intent was cancelled, denied, held or completed. A directly submitted
	// operation is also a fence; never recover behind its cancellation/uncertainty.
	// Compare parsed times, not RFC3339 text with variable fractional precision.
	// Millisecond ties conservatively fence rather than ordering by random IDs.
	// Event sequence is the durable acceptance order even if the wall clock
	// moves backwards. When another intent's timestamp is unreadable, it must
	// have proof of an earlier acceptance or conservatively fence this retry.
	var accepted int64
	err := tx.QueryRowContext(ctx, `SELECT sequence FROM events WHERE project_id=? AND resource_id=? AND event_type='review.selection_requested' AND revision=1 ORDER BY sequence DESC LIMIT 1`, r.ProjectID, r.ID).Scan(&accepted)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var superseded bool
	err = tx.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM review_selections s WHERE s.project_id=?1 AND s.channel=?2 AND s.id<>?3
 AND (julianday(s.created_at)>=julianday(?4) OR (julianday(s.created_at) IS NULL AND NOT EXISTS(
  SELECT 1 FROM events e WHERE e.project_id=s.project_id AND e.resource_id=s.id
  AND e.event_type='review.selection_requested' AND e.revision=1 AND e.sequence<?5)))
) OR EXISTS(
 SELECT 1 FROM review_operations o WHERE o.project_id=?1 AND o.channel=?2
 AND (julianday(o.created_at)>=julianday(?4) OR (julianday(o.created_at) IS NULL AND NOT EXISTS(
  SELECT 1 FROM events e WHERE e.project_id=o.project_id AND e.resource_id=o.id
  AND e.event_type='review.requested' AND e.revision=1 AND e.sequence<?5)))
) OR EXISTS(
 SELECT 1 FROM events e JOIN review_selections s ON s.project_id=e.project_id AND s.id=e.resource_id
 WHERE e.project_id=?1 AND e.sequence>?5 AND e.event_type='review.selection_requested' AND s.channel=?2
) OR EXISTS(
 SELECT 1 FROM events e JOIN review_operations o ON o.project_id=e.project_id AND o.id=e.resource_id
 WHERE e.project_id=?1 AND e.sequence>?5 AND e.event_type='review.requested' AND o.channel=?2
)`, r.ProjectID, r.Channel, r.ID, r.CreatedAt, accepted).Scan(&superseded)
	return superseded, err
}

func (e *Engine) retryAutomaticSourceChannelTx(ctx context.Context, tx *sql.Tx, project, basis string, schedulingRevision int64, now time.Time, channel string) (bool, error) {
	r, err := e.automaticSourceRetryCandidate(ctx, tx, project, basis, schedulingRevision, now, channel)
	if err != nil || r == nil {
		return false, err
	}
	if err = updateRunAt(ctx, tx, *r, "queued", "", "", now); err != nil {
		return false, err
	}
	return true, nil
}

// retryAutomaticSourceTx only requeues a previously accepted read-only intent.
// It is called after the normal coordinator's restore, authorizer, pause and
// active-operation checks, and only for an already suppressed semantic basis.
// No operation, attempt, grant or new selection is created here.
func (e *Engine) retryAutomaticSourceTx(ctx context.Context, tx *sql.Tx, project, basis string, schedulingRevision int64, now time.Time) (bool, error) {
	return e.retryAutomaticSourceChannelTx(ctx, tx, project, basis, schedulingRevision, now, "hosted")
}
