package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// HostedUnreadReleaseDomain records an agent's decision to release the lane
// hold of a finished Hosted review that could not be imported. The review is
// not recovered; its findings stay unread and the reason is kept.
const HostedUnreadReleaseDomain = "review_hosted_unread_releases"

// HostedUnreadReleaseValidSQL is true for a release row r whose operation o is
// the same project's Hosted operation of attempt r.attempt_id that ended
// failed / hosted_finished_incomplete, or was recovered after the release.
const HostedUnreadReleaseValidSQL = `(o.id=r.operation_id AND o.project_id=r.project_id AND o.attempt_id=r.attempt_id AND o.channel='hosted'
AND (o.state='failed' AND o.reason='` + HostedFinishedIncompleteReason + `' OR o.state='completed' AND o.reason='hosted_retained_evidence_recovered')
AND julianday(r.released_at) IS NOT NULL)`

// hostedUnreadUndecidedFor is true for review_operations row o (named by
// alias) when it is a finished Hosted review that could not be imported and
// that no agent has recovered or released. A legacy continuation receipt
// (minted before December 2026) hands its root to that one child until the
// child finishes.
func hostedUnreadUndecidedFor(o string) string {
	return o + `.channel='hosted' AND ` + o + `.state='failed' AND ` + o + `.reason='` + HostedFinishedIncompleteReason + `'
 AND NOT EXISTS(SELECT 1 FROM review_hosted_unread_releases rel WHERE rel.attempt_id=` + o + `.attempt_id)
 AND NOT EXISTS(SELECT 1 FROM review_hosted_continuations cont WHERE cont.root_operation=` + o + `.id
  AND NOT EXISTS(SELECT 1 FROM review_operations child WHERE child.id=cont.child_operation AND child.state IN ('completed','failed','cancelled')))`
}

// hostedPullClosedFor is true when the current review snapshot records the
// PR of review_operations row o (named by alias) as closed or merged.
func hostedPullClosedFor(o string) string {
	return `EXISTS(SELECT 1 FROM review_current_pulls cp
 JOIN review_pull_memberships cm ON cm.project_id=cp.project_id AND cm.number=cp.number AND cm.start_revision=cp.start_revision
 JOIN review_pull_versions cv ON cv.project_id=cm.project_id AND cv.number=cm.number AND cv.version_revision=cm.version_revision
 WHERE cp.project_id=` + o + `.project_id AND cp.number=` + o + `.pull_number AND cv.state IN ('closed','merged'))`
}

var hostedUnreadUndecided = hostedUnreadUndecidedFor("o")

// HostedUnreadUndecidedSQL and HostedPullClosedSQL let instance health report
// the same unread Hosted reviews that hold a lane.
func HostedUnreadUndecidedSQL(alias string) string { return hostedUnreadUndecidedFor(alias) }
func HostedPullClosedSQL(alias string) string      { return hostedPullClosedFor(alias) }

type hostedUnreadReleaseRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	OperationID      string `json:"operation_id"`
	Reason           string `json:"reason"`
}

type hostedUnreadReleaseReceipt struct {
	AttemptID   string `json:"attempt_id"`
	OperationID string `json:"operation_id"`
	Revision    int64  `json:"revision"`
	State       string `json:"state"`
	Reason      string `json:"reason"`
	ReleasedAt  string `json:"released_at"`
}

func validUnreadReleaseReason(reason string) bool {
	return strings.TrimSpace(reason) != "" && safeText(reason, 1024)
}

func (e *Engine) releaseUnreadHostedHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var request hostedUnreadReleaseRequest
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	id := r.PathValue("attempt_id")
	if !hostedObservationID(id, "review_attempt_") || request.ExpectedRevision < 3 || request.ExpectedRevision == math.MaxInt64 || !hostedObservationID(request.OperationID, "review_operation_") || !validUnreadReleaseReason(request.Reason) {
		core.WriteError(w, invalid())
		return
	}
	key, err := core.IdempotencyKey(r, "idempotency_key_required")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	mutation := core.Mutation{Operation: "reviews.hosted.unread-release", Target: id, Key: key, Request: request}
	receipt, err := e.store.Mutate(r.Context(), scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
		return releaseUnreadHostedTx(ctx, tx, scope, id, request, time.Now().UTC())
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var released hostedUnreadReleaseReceipt
	if json.Unmarshal(receipt, &released) == nil {
		e.notifyOperation(released.OperationID)
	}
	core.WriteJSON(w, http.StatusOK, json.RawMessage(receipt))
}

func unreadReleaseUnavailable() error {
	return core.Fail("hosted_unread_release_unavailable", "Only an unrecovered failed / hosted_finished_incomplete Hosted review that is not already released can be released.", 409)
}

func releaseUnreadHostedTx(ctx context.Context, tx *sql.Tx, scope core.Scope, id string, request hostedUnreadReleaseRequest, now time.Time) (hostedUnreadReleaseReceipt, error) {
	a, o, err := readHostedAdmittedAttempt(ctx, tx, scope.ProjectID, id, HostedFinishedIncompleteReason)
	if err != nil {
		return hostedUnreadReleaseReceipt{}, err
	}
	if a.State != "failed" || o.State != "failed" || o.Reason != HostedFinishedIncompleteReason || o.ID != request.OperationID || o.AttemptID != a.ID || a.Revision != request.ExpectedRevision {
		return hostedUnreadReleaseReceipt{}, unreadReleaseUnavailable()
	}
	var exists bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_unread_releases WHERE attempt_id=?)`, a.ID).Scan(&exists); err != nil {
		return hostedUnreadReleaseReceipt{}, err
	}
	if exists {
		return hostedUnreadReleaseReceipt{}, unreadReleaseUnavailable()
	}
	at := now.Format(time.RFC3339Nano)
	if _, err = tx.ExecContext(ctx, `INSERT INTO review_hosted_unread_releases(attempt_id,project_id,operation_id,reason,actor_id,released_at) VALUES(?,?,?,?,?,?)`, a.ID, scope.ProjectID, o.ID, request.Reason, scope.PrincipalID, at); err != nil {
		return hostedUnreadReleaseReceipt{}, err
	}
	if err = core.AppendEvent(ctx, tx, scope, "review.hosted_unread_released", a.ID, a.Revision, struct {
		OperationID string `json:"operation_id"`
	}{o.ID}); err != nil {
		return hostedUnreadReleaseReceipt{}, err
	}
	if err = inbox.ResolveOperationAttention(ctx, tx, scope.ProjectID, o.ID); err != nil {
		return hostedUnreadReleaseReceipt{}, err
	}
	return hostedUnreadReleaseReceipt{AttemptID: a.ID, OperationID: o.ID, Revision: a.Revision, State: "released", Reason: request.Reason, ReleasedAt: at}, nil
}
