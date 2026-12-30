package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A CI pass is the project coordinator's word that one PR's CI is green on one
// exact head, for the times FireController itself cannot read it. The merge
// gate uses it only while the CI is unreadable: CI it can read decides as
// usual, review obligations still hold the PR, and a new head needs a new pass.
// The first read of a failure ends the pass for good: if the CI can't be read
// again later, somebody has to look at it again (withdrawMergeCIPass).
// GitHub's own required checks are untouched, so a red check still blocks the
// merge there. Before this only a GitHub admin could get a PR past an outage
// of the reader (23 Dec 2026, about an hour on FireMUD).
type mergeCIPassRequest struct {
	PullNumber int64  `json:"pull_number"`
	HeadSHA    string `json:"head_sha"`
	Reason     string `json:"reason"`
}

type mergeCIPassReceipt struct {
	PullNumber int64  `json:"pull_number"`
	HeadSHA    string `json:"head_sha"`
	Reason     string `json:"reason"`
	WorkerID   string `json:"worker_id"`
	PassedAt   string `json:"passed_at"`
}

func (e *Engine) passMergeCIHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var request mergeCIPassRequest
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	if request.PullNumber < 1 || request.PullNumber > 2147483647 || !sha.MatchString(request.HeadSHA) ||
		strings.TrimSpace(request.Reason) == "" || !safeText(request.Reason, 1024) {
		core.WriteError(w, invalid())
		return
	}
	key, err := core.IdempotencyKey(r, "idempotency_key_required")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	mutation := core.Mutation{Operation: "reviews.merge.ci-pass", Target: request.HeadSHA, Key: key, Request: request}
	receipt, err := e.store.Mutate(r.Context(), scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
		return passMergeCITx(ctx, tx, scope, request, time.Now().UTC())
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	// An old key replays its old receipt, but a failure may have ended that
	// pass since. Only a new pass counts then, so don't report success.
	var saved mergeCIPassReceipt
	if err = json.Unmarshal(receipt, &saved); err != nil {
		core.WriteError(w, err)
		return
	}
	passed, err := e.MergeGateCIPassed(r.Context(), scope.ProjectID, saved.PullNumber, saved.HeadSHA)
	if err == nil && !passed {
		err = core.Fail("ci_pass_ended", "This pass has ended: FireController has read this commit's CI as failed since. Check the CI again and pass the commit with a new idempotency key.", http.StatusConflict)
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, receipt)
}

func passMergeCITx(ctx context.Context, tx *sql.Tx, scope core.Scope, request mergeCIPassRequest, now time.Time) (mergeCIPassReceipt, error) {
	none := mergeCIPassReceipt{}
	coordinator, err := inbox.RoleHolder(ctx, tx, scope.ProjectID, inbox.RoleCoordinator)
	if err != nil {
		return none, err
	}
	if coordinator == "" || scope.WorkerID != coordinator {
		return none, core.Fail("coordinator_required", "Only this project's coordinator can pass a PR whose CI can't be read. Ask the coordinator to check the CI and pass it.", http.StatusForbidden)
	}
	var state, head, ci string
	var gateOnly bool
	err = tx.QueryRowContext(ctx, `SELECT v.state,v.head_sha,v.ci_state,
 EXISTS(SELECT 1 FROM review_ci_gate_only_failures g WHERE g.project_id=v.project_id AND g.pull_number=v.number AND g.head_sha=v.head_sha) FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE c.project_id=? AND c.number=?`, scope.ProjectID, request.PullNumber).Scan(&state, &head, &ci, &gateOnly)
	if errors.Is(err, sql.ErrNoRows) || err == nil && state != "open" {
		return none, core.Fail("not_found", "That PR is not an open PR on this project's review queue.", http.StatusNotFound)
	}
	if err != nil {
		return none, err
	}
	if head != request.HeadSHA {
		return none, &core.Error{Code: "ci_pass_head_changed", Message: "The PR has a different commit now. Check the CI of the current one and pass that.", Status: http.StatusConflict, Details: map[string]any{"current_head_sha": head}}
	}
	if ci == "failure" && !gateOnly {
		return none, core.Fail("ci_pass_failed_checks", "FireController read this commit's CI and a required check failed, so it can't be passed. Fix the check or rerun it.", http.StatusConflict)
	}
	receipt := mergeCIPassReceipt{PullNumber: request.PullNumber, HeadSHA: head, Reason: request.Reason, WorkerID: coordinator, PassedAt: now.Format(time.RFC3339Nano)}
	result, err := tx.ExecContext(ctx, `INSERT INTO review_merge_ci_passes(project_id,pull_number,head_sha,reason,worker_id,actor_id,passed_at) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(project_id,pull_number,head_sha) DO NOTHING`, scope.ProjectID, receipt.PullNumber, head, receipt.Reason, coordinator, scope.PrincipalID, receipt.PassedAt)
	if err != nil {
		return none, err
	}
	if added, err := result.RowsAffected(); err != nil {
		return none, err
	} else if added == 0 {
		// Already passed: the first reason stands.
		err = tx.QueryRowContext(ctx, `SELECT reason,worker_id,passed_at FROM review_merge_ci_passes WHERE project_id=? AND pull_number=? AND head_sha=?`,
			scope.ProjectID, receipt.PullNumber, head).Scan(&receipt.Reason, &receipt.WorkerID, &receipt.PassedAt)
		return receipt, err
	}
	err = core.AppendEvent(ctx, tx, scope, "review.merge_ci_passed", head, 1, struct {
		PullNumber int64  `json:"pull_number"`
		Reason     string `json:"reason"`
	}{receipt.PullNumber, receipt.Reason})
	return receipt, err
}

// ownCIFailed reports a failed required check other than FireController's own
// review gate. That one is red for open reviews and says nothing about the CI.
func ownCIFailed(o reviewprovider.CIObservation) bool {
	gate := false
	for _, check := range o.Assessment.Checks {
		if check.State != "failed" {
			continue
		}
		if !strings.EqualFold(check.Context, reviewprovider.MergeGateContext) {
			return true
		}
		gate = true
	}
	return o.State == "failed" && !gate
}

// settleMergeCIRead applies one CI read to the coordinator's pass: a failure of
// the commit's own CI ends it. A failure of the review gate alone is kept, so
// the stored red CI state doesn't refuse a pass (passMergeCITx).
func settleMergeCIRead(ctx context.Context, tx *sql.Tx, project string, number int64, head string, o reviewprovider.CIObservation) error {
	failed := ownCIFailed(o)
	if o.State == "failed" && !failed {
		_, err := tx.ExecContext(ctx, `INSERT INTO review_ci_gate_only_failures(project_id,pull_number,head_sha) VALUES(?,?,?)
 ON CONFLICT(project_id,pull_number) DO UPDATE SET head_sha=excluded.head_sha`, project, number, head)
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM review_ci_gate_only_failures WHERE project_id=? AND pull_number=?`, project, number); err != nil || !failed {
		return err
	}
	return withdrawMergeCIPass(ctx, tx, project, number, head)
}

// withdrawMergeCIPass ends a pass once the CI of its commit was read as failed.
// Without this a red commit's old pass approved it again at the next unreadable
// read. The row goes, so the coordinator can pass the commit again after a
// rerun; the events keep the history.
func withdrawMergeCIPass(ctx context.Context, tx *sql.Tx, project string, number int64, head string) error {
	result, err := tx.ExecContext(ctx, `DELETE FROM review_merge_ci_passes WHERE project_id=? AND pull_number=? AND head_sha=?`, project, number, head)
	if err != nil {
		return err
	}
	if removed, err := result.RowsAffected(); err != nil || removed == 0 {
		return err
	}
	return core.AppendEvent(ctx, tx, core.Scope{ProjectID: project, PrincipalID: "service-merge-gate"}, "review.merge_ci_pass_withdrawn", head, 1, struct {
		PullNumber int64 `json:"pull_number"`
	}{number})
}

// MergeGateCIFailed tells the engine that the merge gate read this head's CI as
// failed. That ends a coordinator's pass, and the record that only the review
// gate failed, which would allow a new one. It writes only when there is either.
func (e *Engine) MergeGateCIFailed(ctx context.Context, projectID string, number int64, head string) error {
	if ctx == nil || e == nil || e.store == nil || !identifier.MatchString(projectID) {
		return invalid()
	}
	var kept bool
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_merge_ci_passes WHERE project_id=?1 AND pull_number=?2 AND head_sha=?3)
 OR EXISTS(SELECT 1 FROM review_ci_gate_only_failures WHERE project_id=?1 AND pull_number=?2 AND head_sha=?3)`, projectID, number, head).Scan(&kept)
	})
	if err != nil || !kept {
		return err
	}
	return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM review_ci_gate_only_failures WHERE project_id=? AND pull_number=? AND head_sha=?`, projectID, number, head); err != nil {
			return err
		}
		return withdrawMergeCIPass(ctx, tx, projectID, number, head)
	})
}

// MergeGateCIPassed reports whether the coordinator passed this exact head.
func (e *Engine) MergeGateCIPassed(ctx context.Context, projectID string, number int64, head string) (bool, error) {
	if ctx == nil || e == nil || e.store == nil || !identifier.MatchString(projectID) {
		return false, invalid()
	}
	var passed bool
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_merge_ci_passes WHERE project_id=? AND pull_number=? AND head_sha=?)`, projectID, number, head).Scan(&passed)
	})
	return passed && err == nil, err
}
