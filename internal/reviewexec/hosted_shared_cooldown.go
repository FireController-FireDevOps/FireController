package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// hostedSharedCooldownSQL selects the stated CodeRabbit cooldowns still running
// for one project on one provider account, latest first. The limit belongs to
// the account and repository, not to the PR or request that was told about it,
// so a wait counts whatever became of its request: 125 of the 127 FireController
// waits forgotten between 19 and 22 Dec 2026 belonged to a request cancelled by
// a new commit, and the next PR then asked CodeRabbit again. Projects do not
// share waits: CodeRabbit answered "available" in one project while another on
// the same account was used up. It starts from the waits still ahead of now,
// not from every operation of the project.
func hostedSharedCooldownSQL(project, provider, account, now string) string {
	return `SELECT w.retry_not_before FROM review_operation_waits w INDEXED BY review_waits_live_retry
	CROSS JOIN review_operations wo ON wo.id=w.operation_id
	CROSS JOIN review_execution_attempts wa ON wa.id=w.baseline_attempt_id
	WHERE w.retry_not_before<>'' AND rtrim(w.retry_not_before,'Z')>rtrim(` + now + `,'Z')
	AND wo.project_id=` + project + ` AND wo.channel='hosted' AND wo.reason<>'` + unreadableWithdrawnReason + `' AND wa.provider=` + provider + ` AND wa.account=` + account + `
	ORDER BY rtrim(w.retry_not_before,'Z') DESC LIMIT 1`
}

// hostedSharedCooldownUntil returns when the project's known CodeRabbit
// cooldown ends, or the zero time. Every Hosted request of the project waits
// for it instead of asking CodeRabbit again. It needs no clean-up: a wrong or
// early-ending answer holds the lane only until the time CodeRabbit stated.
func hostedSharedCooldownUntil(ctx context.Context, q EvidenceQuery, project, provider, account string, now time.Time) (time.Time, error) {
	var stated string
	err := q.QueryRowContext(ctx, hostedSharedCooldownSQL("?1", "?2", "?3", "?4"), project, provider, account, now.UTC().Format(time.RFC3339Nano)).Scan(&stated)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, err
	}
	var refiled string
	err = q.QueryRowContext(ctx, refiledHostedWaitSQL("?1", "?2"), project, now.UTC().Format(time.RFC3339Nano)).Scan(&refiled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, err
	}
	stated = max(stated, refiled)
	if stated == "" {
		return time.Time{}, nil
	}
	until, err := time.Parse(time.RFC3339Nano, stated)
	if err != nil {
		return time.Time{}, waitUnavailable()
	}
	return until, nil
}

func (e *Engine) hostedSharedCooldownPending(ctx context.Context, q EvidenceQuery, o Operation, c Configuration) (bool, error) {
	capability, ok := e.capabilities[c.CapabilityID]
	if o.Channel != "hosted" || !ok || capability.Fingerprint != o.CapabilityFingerprint {
		return false, nil
	}
	until, _, err := hostedCooldownUntil(ctx, q, o.ProjectID, capability.Provider, capability.Account, e.sampleExecutionTime())
	return !until.IsZero(), err
}

// hostedCooldownUntil returns when the last stated CodeRabbit wait that holds
// the project's Hosted requests ends: the project's own review allowance or
// the account's chat limit, and whether it is the chat limit. It returns the
// zero time when there is none.
func hostedCooldownUntil(ctx context.Context, q EvidenceQuery, project, provider, account string, now time.Time) (time.Time, bool, error) {
	until, err := hostedSharedCooldownUntil(ctx, q, project, provider, account, now)
	if err != nil {
		return time.Time{}, false, err
	}
	chat, err := hostedChatCooldownUntil(ctx, q, provider, account, now.UTC())
	if err != nil {
		return time.Time{}, false, err
	}
	// The request that met the chat limit waits for the same time.
	if chat.IsZero() || chat.Before(until) {
		return until, false, nil
	}
	return chat, true, nil
}

// queueAheadOfHostedRequests keeps the part of order before the first PR whose
// queued Hosted request can take the next slot. A paused PR or request cannot.
func queueAheadOfHostedRequests(ctx context.Context, tx *sql.Tx, project string, order []int64) ([]int64, error) {
	queue, err := json.Marshal(order)
	if err != nil {
		return nil, err
	}
	var first int64
	err = tx.QueryRowContext(ctx, `SELECT q.value FROM json_each(?) q WHERE EXISTS(SELECT 1 FROM review_operations o
	WHERE o.project_id=? AND o.pull_number=q.value AND o.channel='hosted' AND o.state='queued'
	AND NOT EXISTS(SELECT 1 FROM review_operation_waits w WHERE w.operation_id=o.id AND w.paused=1))
	AND NOT EXISTS(SELECT 1 FROM review_pull_scheduling s WHERE s.project_id=? AND s.pull_number=q.value AND s.paused=1)
	ORDER BY q.key LIMIT 1`, string(queue), project, project).Scan(&first)
	if errors.Is(err, sql.ErrNoRows) {
		return order, nil
	}
	if err != nil {
		return nil, err
	}
	return order[:slices.Index(order, first)], nil
}
