package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// A Hosted allowance query that received no reply during preparation keeps a
// bounded, durable recheck of that same posted query on a growing backoff.
// The recheck reads GitHub only; it never posts. A reply counts only when it is
// attributed to this query by the same rule preparation uses (the first
// CodeRabbit reply after the query and before any newer command). When it says
// reviews are available, the wait files one fresh request for the same head
// under the original requester; that request runs normal preflight with a
// fresh allowance query and every admission check. When it states a wait, the
// request is filed once that wait ends. A silent query is re-asked once. The
// generation cap bounds a replacement chain, and a chain that ends without a
// replacement is an owned blocked-review condition for the PR's review owner
// (BlockedPulls).
const (
	HostedReplyCallTimeout                = 30 * time.Second // Existing per-check provider timeout.
	HostedReplyReplacementRequestCapacity = "replacement_request_capacity"
	HostedReplyCooldownElapsed            = "reply_cooldown_window_elapsed"
	HostedReplyWaitReason                 = "hosted_allowance_reply_pending"
	hostedReplyWaitWindow                 = 2 * time.Hour
	hostedReplyWaitGenerations            = 3
	// CodeRabbit does not answer a query it dropped, so a silent query is
	// re-asked once after hostedReplyFirstWait; the re-ask waits longer, then
	// the lane alerts as a stuck review (Ben, 8 Dec 2026).
	hostedReplyFirstWait = 10 * time.Minute
	hostedReplyReaskWait = 30 * time.Minute
	// hostedReplyReasked marks an unanswered wait that filed its one re-ask.
	hostedReplyReasked          = "no_reply_reasked"
	hostedReplySourceReadFailed = "source_read_failed"
	hostedReplyWaitBatch        = 16
)

// Backoff between rechecks of one waiting query. The last step repeats until
// the window ends. Each check is one pull read and one comment-history read.
var hostedReplyWaitSchedule = []time.Duration{2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute}

// HostedReplyWait is the read projection of one waiting query. It grants nothing.
type HostedReplyWait struct {
	OperationID            string `json:"operation_id"`
	AttemptID              string `json:"attempt_id"`
	State                  string `json:"state"`
	Checks                 int64  `json:"checks"`
	NextCheckAt            string `json:"next_check_at,omitempty"`
	DeadlineAt             string `json:"deadline_at"`
	ReplacementOperationID string `json:"replacement_operation_id,omitempty"`
	Outcome                string `json:"outcome,omitempty"`
}

// HostedReplyCheck is one due recheck handed to the Hosted driver.
type HostedReplyCheck struct {
	ProjectID   string
	OperationID string
	PullNumber  int64
	HeadSHA     string
	Checks      int64
	Query       HostedAllowanceQuery
	// Repository is the current locally bound name for Query.Anchor.RepositoryID.
	// The retained query anchor stays unchanged for attribution.
	Repository string
}

// hostedReplyCreatedOrder compares the UTC RFC3339Nano values written by
// stamp, including existing rows with short or absent fractional seconds.
// The SQL expression pads to nanoseconds without SQLite date-function rounding.
func hostedReplyCreatedOrder(column string) string {
	return "(substr(" + column + ",1,19)||substr(rtrim(substr(" + column + ",21),'Z')||'000000000',1,9))"
}

func replyWaitTime(value string) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, value)
	return at
}

func nextReplyCheck(checks int64, now, deadline time.Time) time.Time {
	step := hostedReplyWaitSchedule[len(hostedReplyWaitSchedule)-1]
	if checks < int64(len(hostedReplyWaitSchedule)) {
		step = hostedReplyWaitSchedule[checks]
	}
	next := now.Add(step)
	if next.After(deadline) {
		next = deadline
	}
	return next
}

// adoptHostedReplyWaits starts a wait for each recent reply-pending hold. Older
// holds stay terminal history. A newer Hosted request for the same PR, or the
// generation cap of a replacement chain, records the wait as already ended.
func (e *Engine) adoptHostedReplyWaits(ctx context.Context, tx *sql.Tx, now time.Time) error {
	cutoff := now.Add(-hostedReplyWaitWindow).UTC().Format(time.RFC3339)
	rows, err := tx.QueryContext(ctx, `SELECT o.id,o.project_id,o.attempt_id,o.pull_number,o.head_sha,o.capability_fingerprint,o.updated_at,o.created_at FROM review_operations o
 WHERE o.channel='hosted' AND o.state='held' AND o.reason=? AND o.attempt_id<>'' AND substr(o.updated_at,1,19)>=substr(?,1,19)
 AND NOT EXISTS(SELECT 1 FROM review_hosted_reply_waits w WHERE w.operation_id=o.id) ORDER BY o.updated_at,o.id LIMIT ?`, HostedReplyWaitReason, cutoff, hostedReplyWaitBatch)
	if err != nil {
		return err
	}
	var found []hostedReplyCandidate
	for rows.Next() {
		var c hostedReplyCandidate
		if err := rows.Scan(&c.id, &c.project, &c.attempt, &c.pull, &c.head, &c.fingerprint, &c.updated, &c.created); err != nil {
			rows.Close()
			return err
		}
		found = append(found, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, c := range found {
		if err := e.adoptHostedReplyCandidate(ctx, tx, c, now, time.Time{}); err != nil {
			return err
		}
	}
	return nil
}

type hostedReplyCandidate struct {
	id, project, attempt, head, fingerprint, updated, created string
	pull                                                      int64
}

// hostedReplyChain returns an operation's place in its replacement chain and how
// long its question may stay unanswered.
func hostedReplyChain(ctx context.Context, tx *sql.Tx, operation string) (int64, time.Duration, error) {
	var parent int64
	var outcome string
	err := tx.QueryRowContext(ctx, `SELECT generation,outcome FROM review_hosted_reply_waits WHERE replacement_operation_id=?`, operation).Scan(&parent, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, hostedReplyFirstWait, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if outcome == hostedReplyReasked {
		return parent + 1, hostedReplyReaskWait, nil
	}
	return parent + 1, hostedReplyFirstWait, nil
}

func (e *Engine) adoptHostedReplyCandidate(ctx context.Context, tx *sql.Tx, c hostedReplyCandidate, now, floor time.Time) error {
	held := replyWaitTime(c.updated)
	if held.IsZero() {
		return nil
	}
	generation, window, err := hostedReplyChain(ctx, tx, c.id)
	if err != nil {
		return err
	}
	var newer bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations WHERE project_id=? AND pull_number=? AND channel='hosted' AND id<>? AND (`+hostedReplyCreatedOrder("created_at")+`>`+hostedReplyCreatedOrder("?4")+` OR `+hostedReplyCreatedOrder("created_at")+`=`+hostedReplyCreatedOrder("?5")+` AND id>?))`, c.project, c.pull, c.id, c.created, c.created, c.id).Scan(&newer); err != nil {
		return err
	}
	state, outcome := "waiting", ""
	if newer {
		state, outcome = "superseded", "newer_request"
	} else if generation >= hostedReplyWaitGenerations {
		state, outcome = "expired", "generation_limit"
	}
	deadline := held.Add(window)
	next := nextReplyCheck(0, held, deadline)
	if state == "waiting" && floor.After(next) {
		// A closed source gate is not silence. Preserve the ordinary bound
		// unless needed to leave one scheduled read slot after the floor.
		next = floor
		if afterGate := floor.Add(time.Minute); afterGate.After(deadline) {
			deadline = afterGate
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO review_hosted_reply_waits(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,outcome,updated_at) VALUES(?,?,?,?,?,?,?,?,0,?,?,?,?)`,
		c.id, c.project, c.attempt, c.pull, c.head, c.fingerprint, generation, state, next.UTC().Format(time.RFC3339Nano), deadline.UTC().Format(time.RFC3339Nano), outcome, now.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return nil
}

// retireUnownedHostedReplyWaits ends waits posted under a Hosted capability
// that is no longer configured. Nothing polls them, so they would refuse every
// new Hosted request on the same head.
func (e *Engine) retireUnownedHostedReplyWaits(ctx context.Context, tx *sql.Tx, now time.Time) error {
	fingerprints := []string{}
	for _, capability := range e.capabilities {
		if slices.Contains(capability.Channels, "hosted") {
			fingerprints = append(fingerprints, capability.Fingerprint)
		}
	}
	encoded, err := json.Marshal(fingerprints)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE review_hosted_reply_waits SET state='superseded',outcome='capability_changed',updated_at=?
 WHERE state='waiting' AND capability_fingerprint NOT IN (SELECT value FROM json_each(?))`, now.UTC().Format(time.RFC3339Nano), string(encoded))
	return err
}

// DueHostedReplyChecks adopts new holds and returns waits due for a recheck on
// this capability. Waits past their deadline end as expired here.
func (e *Engine) DueHostedReplyChecks(ctx context.Context, capabilityID string) ([]HostedReplyCheck, error) {
	capability, ok := e.capabilities[capabilityID]
	if !ok {
		return nil, invalid()
	}
	var result []HostedReplyCheck
	err := e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		result = nil
		now := e.sampleExecutionTime().UTC()
		if err := e.retireUnownedHostedReplyWaits(ctx, tx, now); err != nil {
			return err
		}
		if err := e.adoptHostedReplyWaits(ctx, tx, now); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT operation_id,project_id,attempt_id,pull_number,head_sha,checks,next_check_at,deadline_at,outcome FROM review_hosted_reply_waits WHERE state='waiting' AND capability_fingerprint=? ORDER BY next_check_at,operation_id`, capability.Fingerprint)
		if err != nil {
			return err
		}
		type waiting struct {
			check          HostedReplyCheck
			attempt        string
			next, deadline time.Time
			outcome        string
		}
		var all []waiting
		for rows.Next() {
			var w waiting
			var next, deadline string
			if err := rows.Scan(&w.check.OperationID, &w.check.ProjectID, &w.attempt, &w.check.PullNumber, &w.check.HeadSHA, &w.check.Checks, &next, &deadline, &w.outcome); err != nil {
				rows.Close()
				return err
			}
			w.next, w.deadline = replyWaitTime(next), replyWaitTime(deadline)
			all = append(all, w)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		settled := 0
		for _, w := range all {
			// The last check is scheduled at the deadline; its result ends the wait.
			if now.Before(w.next) || len(result)+settled >= hostedReplyWaitBatch {
				continue
			}
			o, err := readOperationBase(ctx, tx, w.check.ProjectID, w.check.OperationID)
			if err != nil {
				return err
			}
			if o.State != "held" || o.Reason != HostedReplyWaitReason || o.AttemptID != w.attempt {
				if err := endHostedReplyWait(ctx, tx, o.ID, "superseded", "operation_changed", "", now); err != nil {
					return err
				}
				continue
			}
			if w.outcome == HostedReplyCooldownElapsed {
				// A known reply left no full provider call slot. Settle without a
				// read or re-ask, and never before the retained deadline.
				if !w.deadline.IsZero() && !now.Before(w.deadline) {
					if err := endHostedReplyWait(ctx, tx, o.ID, "expired", w.outcome, "", now); err != nil {
						return err
					}
					settled++
				}
				continue
			}
			a, err := readAttempt(ctx, tx, o.ProjectID, o.AttemptID)
			if err != nil {
				return err
			}
			query, err := readHostedQuery(ctx, tx, a, o)
			// A failed local read is not proof that the query is absent.
			if err != nil && !storedAllowanceUnavailable(allowanceDependencyError(err)) {
				return err
			}
			if err != nil || query.Comment == nil {
				// Without a retained posted query there is nothing to recheck.
				if endErr := endHostedReplyWait(ctx, tx, o.ID, "expired", "query_unavailable", "", now); endErr != nil {
					return endErr
				}
				continue
			}
			w.check.Query = query
			// Use only the current project binding for this exact retained identity.
			// A missing or invalid binding leaves the destination unavailable; the
			// driver must not fall back to the historical name or query GitHub for it.
			err = tx.QueryRowContext(ctx, `SELECT repository FROM projects WHERE id=? AND github_repository_id=?`, w.check.ProjectID, query.Anchor.RepositoryID).Scan(&w.check.Repository)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if !repository.MatchString(w.check.Repository) {
				w.check.Repository = ""
			}
			result = append(result, w.check)
		}
		return nil
	})
	return result, err
}

func endHostedReplyWait(ctx context.Context, tx *sql.Tx, operationID, state, outcome, replacement string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE review_hosted_reply_waits SET state=?,outcome=?,replacement_operation_id=?,updated_at=? WHERE operation_id=? AND state='waiting'`, state, outcome, replacement, now.UTC().Format(time.RFC3339Nano), operationID)
	return err
}

// HostedReplyObservation is what one recheck saw on GitHub.
type HostedReplyObservation struct {
	// A failed source read supplies neither target state nor evidence of silence.
	SourceReadFailed bool
	// A verified provider-imposed earliest next read, not a provider reply.
	SourceRetryNotBefore time.Time
	// CurrentHeadSHA is the pull request's head at the time of the check.
	CurrentHeadSHA string
	// Open reports whether the pull request is still open.
	Open bool
	// Replied reports a CodeRabbit allowance reply attributed to the waiting
	// query: reviews available, or a stated wait (RetryNotBefore).
	Replied bool
	// RetryNotBefore is the latest wait a reply stated (cooldown or chat
	// limit). The replacement request is not filed before it.
	RetryNotBefore time.Time
}

// RecordHostedReplyCheck applies one recheck result. The guarded state change
// and the replacement request share one transaction, so a duplicate check,
// a duplicate reply or a restart can file at most one replacement.
func (e *Engine) RecordHostedReplyCheck(ctx context.Context, check HostedReplyCheck, seen HostedReplyObservation) (HostedReplyWait, error) {
	var result HostedReplyWait
	filed := false
	err := e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		filed = false
		now := e.sampleExecutionTime().UTC()
		var state, deadline, attempt string
		var checks int64
		err := tx.QueryRowContext(ctx, `SELECT state,checks,deadline_at,attempt_id FROM review_hosted_reply_waits WHERE operation_id=? AND project_id=?`, check.OperationID, check.ProjectID).Scan(&state, &checks, &deadline, &attempt)
		if err != nil {
			return err
		}
		result = HostedReplyWait{OperationID: check.OperationID, AttemptID: attempt, State: state, Checks: checks, DeadlineAt: deadline}
		if state != "waiting" || checks != check.Checks {
			return nil
		}
		switch {
		case seen.SourceReadFailed:
			end := replyWaitTime(deadline)
			floor := seen.SourceRetryNotBefore
			if floor.After(now.Add(24 * time.Hour)) {
				floor = time.Time{}
			}
			if !now.Before(end) || floor.After(end) {
				// The existing window stops automatic polling, not custody
				// of an unanswered same-head query. A proved newer head or
				// authorized explicit abandonment can retire it.
				result.State, result.Outcome = "expired", hostedReplySourceReadFailed
				if floor.After(now) {
					result.NextCheckAt = floor.UTC().Format(time.RFC3339Nano)
				}
				if err := endHostedReplyWait(ctx, tx, check.OperationID, result.State, result.Outcome, "", now); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, `UPDATE review_hosted_reply_waits SET next_check_at=? WHERE operation_id=? AND state='expired' AND outcome=?`,
					retainedHostedReplyFloor(result.NextCheckAt, deadline), check.OperationID, hostedReplySourceReadFailed)
				return err
			}
			next := nextReplyCheck(checks+1, now, end)
			if floor.After(next) {
				next = floor
			}
			result.Checks, result.NextCheckAt = checks+1, next.UTC().Format(time.RFC3339Nano)
			_, err := tx.ExecContext(ctx, `UPDATE review_hosted_reply_waits SET checks=?,next_check_at=?,updated_at=? WHERE operation_id=? AND state='waiting' AND checks=?`,
				checks+1, result.NextCheckAt, now.Format(time.RFC3339Nano), check.OperationID, checks)
			return err
		case !seen.Open:
			result.State, result.Outcome = "superseded", "target_closed"
			return endHostedReplyWait(ctx, tx, check.OperationID, result.State, result.Outcome, "", now)
		case seen.CurrentHeadSHA != check.HeadSHA:
			result.State, result.Outcome = "superseded", "head_changed"
			return endHostedReplyWait(ctx, tx, check.OperationID, result.State, result.Outcome, "", now)
		case !seen.Replied:
			end := replyWaitTime(deadline)
			if !now.Before(end) {
				result.State, result.Outcome = "expired", "no_reply"
				if err := endHostedReplyWait(ctx, tx, check.OperationID, result.State, result.Outcome, "", now); err != nil {
					return err
				}
				// Re-ask once: a silent CodeRabbit gets one fresh query. If
				// that one also expires unanswered, no replacement is filed
				// and the PR's review owner is told (BlockedPulls).
				var reasked bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_reply_waits WHERE replacement_operation_id=? AND outcome=?)`, check.OperationID, hostedReplyReasked).Scan(&reasked); err != nil || reasked {
					return err
				}
				replacement, outcome, err := e.fileExpiredHostedReplyReplacement(ctx, tx, check)
				if err != nil {
					return err
				}
				if replacement != "" {
					outcome = hostedReplyReasked
				}
				result.ReplacementOperationID, result.Outcome = replacement, outcome
				filed = replacement != ""
				_, err = tx.ExecContext(ctx, `UPDATE review_hosted_reply_waits SET replacement_operation_id=?,outcome=? WHERE operation_id=?`, replacement, outcome, check.OperationID)
				return err
			}
			next := nextReplyCheck(checks+1, now, end)
			result.Checks, result.NextCheckAt = checks+1, next.Format(time.RFC3339Nano)
			_, err := tx.ExecContext(ctx, `UPDATE review_hosted_reply_waits SET checks=?,next_check_at=?,updated_at=? WHERE operation_id=? AND state='waiting' AND checks=?`, checks+1, result.NextCheckAt, now.Format(time.RFC3339Nano), check.OperationID, checks)
			return err
		}
		// The final check at the deadline may still use a reply, but an
		// overdue reply may neither file a replacement nor extend the wait.
		if now.After(replyWaitTime(deadline)) {
			result.State, result.Outcome = "expired", "reply_deadline_passed"
			return endHostedReplyWait(ctx, tx, check.OperationID, result.State, result.Outcome, "", now)
		}
		// A reply that states a wait ("more reviews in 11 minutes") defers the
		// replacement until then; filing at once only posted another query.
		if seen.RetryNotBefore.After(now) {
			next := seen.RetryNotBefore.UTC().Format(time.RFC3339Nano)
			end := deadline
			cutoff := replyWaitTime(deadline)
			if seen.RetryNotBefore.After(cutoff) {
				end = seen.RetryNotBefore.Add(time.Minute).UTC().Format(time.RFC3339Nano)
			} else if cutoff.Sub(seen.RetryNotBefore) < HostedReplyCallTimeout {
				next, result.Outcome = deadline, HostedReplyCooldownElapsed
			}
			result.Checks, result.NextCheckAt, result.DeadlineAt = checks+1, next, end
			_, err := tx.ExecContext(ctx, `UPDATE review_hosted_reply_waits SET checks=?,next_check_at=?,deadline_at=?,outcome=?,updated_at=? WHERE operation_id=? AND state='waiting' AND checks=?`, checks+1, next, end, result.Outcome, now.Format(time.RFC3339Nano), check.OperationID, checks)
			return err
		}
		// End the wait first so the request guard below does not refuse its
		// own replacement.
		if err := endHostedReplyWait(ctx, tx, check.OperationID, "replied", "", "", now); err != nil {
			return err
		}
		result.State = "replied"
		replacement, outcome, err := e.fileHostedReplyReplacement(ctx, tx, check)
		if err != nil {
			return err
		}
		result.ReplacementOperationID, result.Outcome = replacement, outcome
		filed = replacement != ""
		_, err = tx.ExecContext(ctx, `UPDATE review_hosted_reply_waits SET replacement_operation_id=?,outcome=? WHERE operation_id=?`, replacement, outcome, check.OperationID)
		return err
	})
	if err == nil && filed {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
	return result, err
}

// Keep expiry outside the replacement savepoint. Ordinary capacity refusal
// must not retain any writes staged by replacement admission.
func (e *Engine) fileExpiredHostedReplyReplacement(ctx context.Context, tx *sql.Tx, check HostedReplyCheck) (string, string, error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT hosted_reply_expired_replacement`); err != nil {
		return "", "", err
	}
	replacement, outcome, err := e.fileHostedReplyReplacement(ctx, tx, check)
	if err != nil {
		var refusal *core.Error
		if !errors.As(err, &refusal) || refusal.Status != 503 || refusal.Code != "overloaded" || refusal.Message != reviewRequestCapacityMessage {
			return "", "", err
		}
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO hosted_reply_expired_replacement`); err != nil {
			return "", "", err
		}
		replacement, outcome = "", HostedReplyReplacementRequestCapacity
	}
	if _, err := tx.ExecContext(ctx, `RELEASE hosted_reply_expired_replacement`); err != nil {
		return "", "", err
	}
	return replacement, outcome, nil
}

// fileHostedReplyReplacement files one ordinary request under the original
// requester's still-current authority. A policy refusal is recorded as the
// outcome; it never bypasses admission.
func (e *Engine) fileHostedReplyReplacement(ctx context.Context, tx *sql.Tx, check HostedReplyCheck) (string, string, error) {
	o, err := readOperationBase(ctx, tx, check.ProjectID, check.OperationID)
	if err != nil {
		return "", "", err
	}
	scope, err := e.hostedReplyScope(ctx, tx, o)
	if err != nil {
		var refusal *core.Error
		if errors.As(err, &refusal) {
			return "", "automation_authorization_changed", nil
		}
		return "", "", err
	}
	_, revision, err := readConfiguration(ctx, tx, o.ProjectID)
	if err != nil {
		var refusal *core.Error
		if errors.As(err, &refusal) {
			return "", refusal.Code, nil
		}
		return "", "", err
	}
	// A refusal can come after the operation row is written, such as a closed
	// lane. Undo it so the refused replacement does not stay queued.
	if _, err := tx.ExecContext(ctx, `SAVEPOINT hosted_reply_replacement`); err != nil {
		return "", "", err
	}
	receipt, err := e.enqueueRequestTx(ctx, tx, scope, Request{ExpectedConfigurationRevision: revision, PullNumber: o.PullNumber, Channel: "hosted", HeadSHA: o.HeadSHA, AllowOutOfOrder: o.AllowOutOfOrder, OverrideFileLimit: o.OverrideFileLimit}, "")
	if err != nil {
		var refusal *core.Error
		if errors.As(err, &refusal) && refusal.Status >= 400 && refusal.Status < 500 {
			if _, err := tx.ExecContext(ctx, `ROLLBACK TO hosted_reply_replacement`); err != nil {
				return "", "", err
			}
			if _, err := tx.ExecContext(ctx, `RELEASE hosted_reply_replacement`); err != nil {
				return "", "", err
			}
			return "", refusal.Code, nil
		}
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `RELEASE hosted_reply_replacement`); err != nil {
		return "", "", err
	}
	return receipt.ID, "", nil
}

// hostedReplyScope revalidates the original requester: one of the principal's
// unrevoked credentials must still grant project write with the same active worker.
func (e *Engine) hostedReplyScope(ctx context.Context, tx *sql.Tx, o Operation) (core.Scope, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM credentials WHERE principal_id=? AND revoked=0 ORDER BY id LIMIT 32`, o.ActorID)
	if err != nil {
		return core.Scope{}, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return core.Scope{}, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return core.Scope{}, err
	}
	last := error(core.Fail("forbidden", "The original requester is no longer authorized.", 403))
	for _, id := range ids {
		scope, err := e.store.ProjectRequesterScope(ctx, tx, o.ProjectID, o.ActorID, o.WorkerID, id)
		if err == nil {
			return scope, nil
		}
		var refusal *core.Error
		if !errors.As(err, &refusal) {
			return core.Scope{}, err
		}
		last = err
	}
	return core.Scope{}, last
}

func retainedHostedReplyFloor(floor, deadline string) string {
	if floor != "" {
		return floor
	}
	return deadline
}

// requireNoHostedReplyWait keeps a new Hosted request from posting another
// allowance query while this PR's earlier query still awaits CodeRabbit on the
// same head. A different head supersedes the wait.
func requireNoHostedReplyWait(ctx context.Context, tx *sql.Tx, project string, pull int64, head string) error {
	var operation, waitHead, next, deadline, state string
	err := tx.QueryRowContext(ctx, `SELECT operation_id,head_sha,next_check_at,deadline_at,state FROM review_hosted_reply_waits
 WHERE project_id=? AND pull_number=? AND (state='waiting' OR (state='expired' AND outcome=?))
 ORDER BY (head_sha=?) DESC,(state='waiting') DESC,operation_id LIMIT 1`, project, pull, hostedReplySourceReadFailed, head).Scan(&operation, &waitHead, &next, &deadline, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if waitHead != head {
		if state == "expired" {
			// Do not change an expired unknown-source hold based on another
			// request alone. It does not block the new head.
			return nil
		}
		return endHostedReplyWait(ctx, tx, operation, "superseded", "head_changed", "", time.Now().UTC())
	}
	if state == "expired" {
		return &core.Error{Code: "hosted_allowance_reply_waiting", Message: "The source could not be read before the allowance query window ended. This same head is still held; check the original query, then use the existing abandon reply wait control to request another review.", Status: 409,
			Details: map[string]string{"operation_id": operation, "reason": hostedReplySourceReadFailed, "deadline_at": deadline}}
	}
	return &core.Error{Code: "hosted_allowance_reply_waiting", Message: "This PR's earlier CodeRabbit allowance query is still waiting for a reply. FireController rechecks it automatically and files the review when CodeRabbit answers; no new query is posted.", Status: 409,
		Details: map[string]string{"operation_id": operation, "next_check_at": next, "deadline_at": deadline}}
}

// abandonHostedReplyWait ends a waiting recheck at an agent's request so a
// fresh request can post a new query. It changes no operation or attempt.
func (e *Engine) abandonHostedReplyWait(ctx context.Context, tx *sql.Tx, scope core.Scope, o Operation) (OperationControlReceipt, error) {
	if o.ProjectID != scope.ProjectID || o.Channel != "hosted" || o.State != "held" || o.Reason != HostedReplyWaitReason {
		return OperationControlReceipt{}, core.Fail("review_reply_wait_absent", "Only a Hosted review waiting for a CodeRabbit allowance reply can abandon that wait.", 409)
	}
	now := time.Now().UTC()
	// The hold may be newer than the last periodic adoption.
	if err := e.adoptHostedReplyWaits(ctx, tx, now); err != nil {
		return OperationControlReceipt{}, err
	}
	changed, err := tx.ExecContext(ctx, `UPDATE review_hosted_reply_waits SET state='abandoned',outcome='agent_abandoned',updated_at=? WHERE operation_id=?
 AND (state='waiting' OR (state='expired' AND outcome=? AND (next_check_at=deadline_at OR `+hostedReplyCreatedOrder("next_check_at")+`<=`+hostedReplyCreatedOrder("?")+`)))`,
		now.Format(time.RFC3339Nano), o.ID, hostedReplySourceReadFailed, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err != nil {
		return OperationControlReceipt{}, err
	}
	if n, err := changed.RowsAffected(); err != nil || n != 1 {
		if err != nil {
			return OperationControlReceipt{}, err
		}
		var next, deadline string
		readErr := tx.QueryRowContext(ctx, `SELECT next_check_at, deadline_at FROM review_hosted_reply_waits WHERE operation_id=? AND state='expired' AND outcome=?`,
			o.ID, hostedReplySourceReadFailed).Scan(&next, &deadline)
		if readErr != nil && !errors.Is(readErr, sql.ErrNoRows) {
			return OperationControlReceipt{}, readErr
		}
		if readErr == nil && next != deadline && replyWaitTime(next).After(now) {
			return OperationControlReceipt{}, &core.Error{Code: "hosted_allowance_reply_waiting", Message: "The original query is held until the provider's verified retry time. Check it after that time before abandoning the wait.", Status: 409,
				Details: map[string]string{"operation_id": o.ID, "retry_not_before": next, "reason": hostedReplySourceReadFailed}}
		}
		return OperationControlReceipt{}, core.Fail("review_reply_wait_absent", "This operation has no active CodeRabbit reply wait.", 409)
	}
	if err := core.AppendEvent(ctx, tx, scope, "review.operation_updated", o.ID, o.Revision, map[string]string{"action": "abandon_reply_wait"}); err != nil {
		return OperationControlReceipt{}, err
	}
	return OperationControlReceipt{ID: o.ID, State: o.State, Revision: o.Revision}, nil
}

// readHostedReplyWait returns the latest wait for this lane, if any.
func readChannelHostedReplyWait(ctx context.Context, tx *sql.Tx, project string, pull int64) (*HostedReplyWait, error) {
	var w HostedReplyWait
	err := tx.QueryRowContext(ctx, `SELECT w.operation_id,w.attempt_id,w.state,w.checks,w.next_check_at,w.deadline_at,w.replacement_operation_id,w.outcome FROM review_hosted_reply_waits w JOIN review_operations o ON o.id=w.operation_id
 WHERE w.project_id=? AND w.pull_number=? AND NOT EXISTS(SELECT 1 FROM review_operations n WHERE n.project_id=o.project_id AND n.pull_number=o.pull_number AND n.channel='hosted' AND (`+hostedReplyCreatedOrder("n.created_at")+`>`+hostedReplyCreatedOrder("o.created_at")+` OR (`+hostedReplyCreatedOrder("n.created_at")+`=`+hostedReplyCreatedOrder("o.created_at")+` AND n.id>o.id)))
 ORDER BY `+hostedReplyCreatedOrder("o.created_at")+` DESC,o.id DESC LIMIT 1`, project, pull).Scan(&w.OperationID, &w.AttemptID, &w.State, &w.Checks, &w.NextCheckAt, &w.DeadlineAt, &w.ReplacementOperationID, &w.Outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if w.State != "waiting" {
		w.NextCheckAt = ""
	}
	return &w, nil
}
