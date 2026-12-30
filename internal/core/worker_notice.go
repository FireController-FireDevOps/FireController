package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// WorkerNotice tells a sender that the worker they just gave work or a
// message to will not act on it soon. The write itself is always accepted.
type WorkerNotice struct {
	WorkerID string `json:"worker_id"`
	// State is "paused", "no_wake_location" or "out_of_usage".
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message"`
}

const (
	WorkerPaused         = "paused"
	WorkerNoWakeLocation = "no_wake_location"
)

// workerNoticeHeader asks for worker_notice in a receipt. Older clients refuse
// fields they don't know. They would call a delivered message uncertain and
// send it again, so the notice only goes to clients that ask for it.
const workerNoticeHeader = "X-FC-Worker-Notice"

// WriteNoticeReceipt writes a stored receipt, without its worker_notice unless
// the request asks for one. The stored receipt keeps the notice, so a replay
// answers each client in the form it understands.
func WriteNoticeReceipt(w http.ResponseWriter, r *http.Request, status int, receipt json.RawMessage) {
	if r.Header.Get(workerNoticeHeader) != "1" {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(receipt, &fields); err != nil {
			WriteError(w, err)
			return
		}
		if _, found := fields["worker_notice"]; found {
			delete(fields, "worker_notice")
			WriteJSON(w, status, fields)
			return
		}
	}
	WriteJSON(w, status, receipt)
}

// WorkerPauseReason reports whether a worker is paused, and why.
func WorkerPauseReason(ctx context.Context, tx *sql.Tx, project, worker string) (paused bool, reason string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT paused,reason FROM worker_pause_state WHERE project_id=? AND worker_id=?`, project, worker).Scan(&paused, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	return paused, reason, err
}

// NoticeForJob returns what to tell whoever gave this worker a job, or nil.
func NoticeForJob(ctx context.Context, tx *sql.Tx, scope Scope, worker string) (*WorkerNotice, error) {
	return workerNotice(ctx, tx, scope, worker,
		"This worker is paused, so nothing will wake it for this job. You may want to give the job to another worker.",
		"This worker has no wake location, so nothing will wake it for this job. It sees the job only when its chat next checks. You may want to give the job to another worker.")
}

// NoticeForMessage returns what to tell whoever messaged this worker, or nil.
func NoticeForMessage(ctx context.Context, tx *sql.Tx, scope Scope, worker string) (*WorkerNotice, error) {
	return workerNotice(ctx, tx, scope, worker,
		"This worker is paused and won't be woken for this message until it is resumed. Don't wait for a quick reply.",
		"This worker has no wake location, so nothing will wake it for this message. It sees the message only when its chat next checks. Don't wait for a quick reply.")
}

// NoticeForQuestion returns what to tell a person who sent a message from a
// page to an agent, the job's agent or the project's coordinator, or nil.
func NoticeForQuestion(ctx context.Context, tx *sql.Tx, scope Scope, worker string, direct, hasJob bool) (*WorkerNotice, error) {
	if direct {
		return workerNotice(ctx, tx, scope, worker,
			"This agent is paused and won't be woken for your message until it is resumed, so don't expect a quick answer.",
			"Nothing can wake this agent for your message. It sees the message only when its chat next checks, so don't expect a quick answer.")
	}
	if hasJob {
		return workerNotice(ctx, tx, scope, worker,
			"The agent on this job is paused and won't be woken for your message until it is resumed, so don't expect a quick answer.",
			"Nothing can wake the agent on this job for your message. It sees the message only when its chat next checks, so don't expect a quick answer.")
	}
	return workerNotice(ctx, tx, scope, worker,
		"The project's coordinator is paused and won't be woken for your message until it is resumed, so don't expect a quick answer.",
		"Nothing can wake the project's coordinator for your message. It sees the message only when its chat next checks, so don't expect a quick answer.")
}

func workerNotice(ctx context.Context, tx *sql.Tx, scope Scope, worker, paused, unreachable string) (*WorkerNotice, error) {
	if worker == "" || worker == scope.WorkerID {
		return nil, nil
	}
	isPaused, reason, err := WorkerPauseReason(ctx, tx, scope.ProjectID, worker)
	if err != nil {
		return nil, err
	}
	if isPaused {
		return &WorkerNotice{WorkerID: worker, State: WorkerPaused, Reason: reason, Message: paused}, nil
	}
	reachable, err := WorkerReachable(ctx, tx, scope.ProjectID, worker)
	if err != nil || reachable {
		return nil, err
	}
	return &WorkerNotice{WorkerID: worker, State: WorkerNoWakeLocation, Message: unreachable}, nil
}

// WorkerReachable says whether anything can wake this worker: a wake location,
// a hosted chat's live event subscription, or a launch that is still starting.
func WorkerReachable(ctx context.Context, tx *sql.Tx, project, worker string) (bool, error) {
	var reachable bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_wake_locations WHERE project_id=?1 AND worker_id=?2)
 OR EXISTS(SELECT 1 FROM connector_event_subscriptions WHERE project_id=?1 AND worker_id=?2 AND unixepoch(expires_at)>?3)
 OR EXISTS(SELECT 1 FROM worker_launches l JOIN worker_startup_receipts s ON s.project_id=l.project_id AND s.launch_id=l.id
  WHERE l.project_id=?1 AND l.worker_id=?2 AND l.state<>'failed'
  AND l.instance_id=(SELECT value FROM metadata WHERE key='instance_id')
  AND s.received_unix=0 AND s.deadline_unix>?3)`, project, worker, time.Now().Unix()).Scan(&reachable)
	return reachable, err
}
