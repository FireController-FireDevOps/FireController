package reviews

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
)

// PublishExecutionQueue publishes the full execution order in the caller's
// transaction. It keeps catalog positions distinct from the saved order so
// a versioned snapshot can continue to serve its original signed cursors.
func PublishExecutionQueue(ctx context.Context, tx *sql.Tx, scope core.Scope, _ []int64, queue []int64, restore int64) (bool, error) {
	return publishExecutionMembership(ctx, tx, scope, queue, restore, nil)
}

// PublishExecutionRetirement publishes a queue removal and its explicit
// retirement in the same snapshot as the replacement execution selection.
func PublishExecutionRetirement(ctx context.Context, tx *sql.Tx, scope core.Scope, queue []int64, retired RetiredPull) (bool, error) {
	return publishExecutionMembership(ctx, tx, scope, queue, 0, &retired)
}

func publishExecutionMembership(ctx context.Context, tx *sql.Tx, scope core.Scope, queue []int64, restore int64, retirement *RetiredPull) (bool, error) {
	if queue == nil || !validQueueMembership(queue) || restore != 0 && !slices.Contains(queue, restore) {
		return false, validationError("Provide a unique execution queue that includes the restored PR.")
	}
	var head, observed, priorVersion sql.NullString
	var previousRevision, repository int64
	err := tx.QueryRowContext(ctx, `SELECT w.snapshot_id,s.observed_at,q.queue_version,COALESCE(w.revision,0),p.github_repository_id
 FROM projects p LEFT JOIN review_workspace w ON w.project_id=p.id
 LEFT JOIN review_snapshots s ON (s.project_id,s.snapshot_id,s.revision)=(w.project_id,w.snapshot_id,w.revision)
 LEFT JOIN review_queue_snapshots q ON (q.project_id,q.snapshot_id)=(w.project_id,w.snapshot_id)
 WHERE p.id=?`, scope.ProjectID).Scan(&head, &observed, &priorVersion, &previousRevision, &repository)
	if err != nil {
		return false, err
	}
	if head.Valid && (!priorVersion.Valid || !observed.Valid) {
		return false, historyInconsistent()
	}
	version, err := RetainQueueMembership(ctx, tx, scope.ProjectID, queue)
	if err != nil {
		return false, err
	}
	if priorVersion.Valid && priorVersion.String == version && restore == 0 && retirement == nil {
		return false, nil
	}
	if previousRevision == math.MaxInt64 {
		return false, core.Fail("revision_exhausted", "The review workspace revision cannot advance further.", 409)
	}
	prior, err := snapshotExecutionMembership(ctx, tx, scope.ProjectID, head.String)
	if err != nil {
		return false, err
	}
	id, next := core.NewID("review_snapshot"), previousRevision+1
	recorded := time.Now().UTC().Format(time.RFC3339Nano)
	if observed.String == "" {
		observed.String = recorded
	}
	digest := sha256.Sum256([]byte(mustJSON([]any{version, restore, retirement})))
	if _, err := tx.ExecContext(ctx, `INSERT INTO review_snapshots(project_id,snapshot_id,revision,repository_id,source,observed_at,recorded_at,payload_sha256)
 VALUES(?,?,?,?,?,?,?,?)`, scope.ProjectID, id, next, repository, "execution-queue", observed.String, recorded, hex.EncodeToString(digest[:])); err != nil {
		return false, err
	}
	write := newHistorySnapshotWrite(scope.ProjectID, next)
	write.executionQueueVersion = version
	if err := write.stageExecutionMembership(ctx, tx, prior, queue, restore, retirement); err != nil {
		return false, err
	}
	if err := write.applyCurrent(ctx, tx, id, previousRevision); err != nil {
		return false, err
	}
	if err := core.AppendEvent(ctx, tx, scope, "review.observed", id, next, map[string]any{"snapshot_id": id, "source": "execution-queue", "queue_edited": true}); err != nil {
		return false, err
	}
	return true, publicsite.Refresh(ctx, tx, scope.ProjectID, PublicSiteReviewFacts)
}

func (w *historySnapshotWrite) stageExecutionMembership(ctx context.Context, tx *sql.Tx, prior, queue []int64, restore int64, retirement *RetiredPull) error {
	type entry struct {
		position int
		body     []any
	}
	entries := make([]entry, 0, len(queue))
	positions := make([]int, 0, len(queue))
	selected := make(map[int64]bool, len(queue))
	priorMembers := queueMembershipSet(prior)
	pullWithPriorMembership := func(number int64) ([]any, int, error) {
		selected := priorMembers[number]
		return retainedTransferPullBodyWithMembership(ctx, w.historyRead(tx), w.project, number, &selected)
	}
	var nextPosition int
	if err := w.scan(ctx, tx, `SELECT COALESCE(MAX(position),-1)+1 FROM review_current_pulls WHERE project_id=?`, []any{w.project}, &nextPosition); err != nil {
		return err
	}
	for _, number := range queue {
		body, position, err := pullWithPriorMembership(number)
		missing := errors.Is(err, sql.ErrNoRows)
		if err != nil && !missing {
			return err
		}
		var retired bool
		if err := w.scan(ctx, tx, `SELECT EXISTS(SELECT 1 FROM review_current_retired WHERE project_id=?1 AND number=?2)
 OR (?3 AND EXISTS(SELECT 1 FROM review_retired_versions WHERE project_id=?1 AND number=?2))`, []any{w.project, number, missing}, &retired); err != nil {
			return err
		}
		switch {
		case retired && number != restore:
			return core.Fail("review_target_retired", "An explicitly retired PR must be reactivated before execution enrollment.", 409)
		case !retired && number == restore:
			return core.Fail("review_target_not_retired", "This PR is not currently retired.", 409)
		case retired:
			if err := w.remove(ctx, tx, historyRetiredRecord, []any{number}); err != nil {
				return err
			}
		}
		if missing {
			body = []any{fmt.Sprintf("PR #%d", number), "unknown", "", "", "", "unknown", "unknown", int64(0), int64(0), int64(0), "[]", "[]", "{}", int64(0)}
			position = nextPosition
			nextPosition++
		}
		selected[number] = true
		entries = append(entries, entry{position, body})
		positions = append(positions, position)
	}
	slices.Sort(positions)
	for i, number := range queue {
		current := entries[i]
		if current.position == positions[i] && current.body[13] == int64(1) {
			continue
		}
		current.body[13] = int64(1)
		if err := w.pull(ctx, tx, number, positions[i], current.body); err != nil {
			return err
		}
	}
	if retirement != nil && (selected[retirement.Number] || !priorMembers[retirement.Number] || !oneOf(retirement.Reason, "superseded", "defunct")) {
		return core.Fail("review_queue_target_missing", "Select a visible PR and explicit retirement reason.", 409)
	}
	for _, number := range prior {
		if selected[number] {
			continue
		}
		body, position, err := pullWithPriorMembership(number)
		if err != nil {
			return err
		}
		retiring := retirement != nil && number == retirement.Number
		if retiring && body[1] == "merged" && retirement.Reason != "superseded" {
			return core.Fail("review_queue_merged", "Merged PRs stay in completed queue history unless explicitly superseded.", 409)
		}
		// Every removed PR becomes catalog-only, including retirements. A
		// subsequent full observation preserves its retirement and evidence
		// through the catalog-only path until explicit reactivation.
		body[13] = int64(0)
		if err := w.pull(ctx, tx, number, position, body); err != nil {
			return err
		}
		if retiring {
			var retirementPosition int
			if err := w.scan(ctx, tx, `SELECT COALESCE(MAX(position),-1)+1 FROM review_current_retired WHERE project_id=?`, []any{w.project}, &retirementPosition); err != nil {
				return err
			}
			if err := w.retired(ctx, tx, number, retirementPosition, retirement.Reason, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// RetireExecutionPull hides a deliberately superseded/defunct scheduling target
// in the caller's queue-change transaction. It preserves every retained record.
// The caller establishes project-write authority and checks pending operations.
func RetireExecutionPull(ctx context.Context, tx *sql.Tx, scope core.Scope, pull int64, reason string) error {
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_current_pulls p WHERE p.project_id=? AND p.number=? AND NOT EXISTS(SELECT 1 FROM review_current_retired r WHERE r.project_id=p.project_id AND r.number=p.number))`, scope.ProjectID, pull).Scan(&visible)
	if err == nil && !visible {
		return core.Fail("review_queue_target_missing", "This PR has no visible queue entry to retire.", 409)
	}
	if err != nil {
		return err
	}
	body, _, err := retainedTransferPullBody(ctx, tx, scope.ProjectID, pull)
	if errors.Is(err, sql.ErrNoRows) {
		return core.Fail("review_queue_target_missing", "This PR has no retained queue entry to retire.", 409)
	}
	if err != nil {
		return err
	}
	if body[13] != int64(1) {
		return core.Fail("review_queue_target_missing", "This PR has no visible queue entry to retire.", 409)
	}
	if body[1] == "merged" && reason != "superseded" {
		return core.Fail("review_queue_merged", "Merged PRs stay in completed queue history unless explicitly superseded.", 409)
	}
	var repository, revision int64
	if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, scope.ProjectID).Scan(&repository); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM review_workspace WHERE project_id=?`, scope.ProjectID).Scan(&revision); err != nil {
		return err
	}
	req := QueueEditRequest{ExpectedRevision: &revision, RepositoryID: repository, Source: "execution-queue-removal", Queue: []QueuePullInput{}, Retired: []RetiredPull{{Number: pull, Reason: reason}}}
	if err := validateQueueEdit(&req); err != nil {
		return err
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = publishQueueEditWithRetirementOwner(ctx, tx, scope, req, encoded, false)
	return err
}
