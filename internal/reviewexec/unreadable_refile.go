package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// unreadableWithdrawnReason marks a queued request that was withdrawn unsent
// because one of its saved records could not be read. The damaged records stay
// as they were, and nothing reads them again.
const unreadableWithdrawnReason = "review_record_unreadable"

// How long the replacement waits before CodeRabbit is asked again when the
// saved wait itself was lost. A Hosted wait covers the whole project.
const (
	unreadableCLIWait    = cliExhaustionRecheckInterval
	unreadableHostedWait = time.Hour
)

func unreadableWithdrawn(o Operation) bool {
	return o.State == "cancelled" && o.Reason == unreadableWithdrawnReason
}

// refiledRequest says what became of a queued request with a damaged record.
type refiledRequest struct {
	successor, notBefore string
}

// refileUnreadable withdraws a queued request whose own saved records cannot
// be read and files it again in the same transaction. It leaves the request
// alone, still held, when it reads fine, when a review may have been sent for
// it, or when today's settings refuse the new request.
func (e *Engine) refileUnreadable(ctx context.Context, project, operation string) (refiledRequest, error) {
	var result refiledRequest
	err := e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		result = refiledRequest{}
		o, err := readOperationIdentity(ctx, tx, project, operation)
		if err != nil {
			return refuseRow(err)
		}
		if o.State != "queued" || o.AttemptID != "" || !validChannel(o.Channel) || o.Revision == math.MaxInt64 {
			return nil
		}
		damaged, err := e.queuedRequestUnreadable(ctx, tx, o)
		if err != nil || !damaged {
			return err
		}
		if sent, err := possiblySent(ctx, tx, o.ID); err != nil || sent {
			return err
		}
		return e.refileUnreadableTx(ctx, tx, o, &result)
	})
	if err != nil {
		return refiledRequest{}, err
	}
	if result.successor != "" {
		e.notifyOperation(operation)
		e.notifyOperation(result.successor)
	}
	return result, nil
}

// queuedRequestUnreadable repeats the reads that a start makes.
func (e *Engine) queuedRequestUnreadable(ctx context.Context, tx *sql.Tx, identity Operation) (bool, error) {
	o, err := readOperation(ctx, tx, identity.ProjectID, identity.ID)
	if err == nil {
		_, err = e.currentExecutionContext(ctx, tx, o)
		var refusal *core.Error
		if errors.As(err, &refusal) && refusal.Status < 500 && !storedRecordRefused(err) {
			err = nil // An ordinary hold.
		}
	}
	if err == nil && o.Channel == "cli" {
		err = requireOwnCLIAllowances(ctx, tx, o)
	}
	if storedRecordRefused(err) {
		return true, ctx.Err()
	}
	return false, err
}

// possiblySent reads the raw attempt and its history, which must both say that
// no review was admitted or sent. Any doubt keeps the request held. So does a
// request that continues an earlier Hosted review: it cannot be filed again.
func possiblySent(ctx context.Context, tx *sql.Tx, operation string) (bool, error) {
	var sent bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_execution_attempts a WHERE a.operation_id=?1 AND NOT (a.state IN ('held','failed','cancelled') AND a.anchor_json='null' AND a.intent='' AND a.external_id=''
  AND EXISTS(SELECT 1 FROM review_execution_transitions t WHERE t.attempt_id=a.id)
  AND NOT EXISTS(SELECT 1 FROM review_execution_transitions t WHERE t.attempt_id=a.id AND (t.external_id<>'' OR t.state NOT IN ('preparing','held','failed','cancelled')))))
 OR EXISTS(SELECT 1 FROM review_execution_reservations r JOIN review_execution_attempts a ON a.id=r.attempt_id WHERE a.operation_id=?1)
 OR EXISTS(SELECT 1 FROM review_execution_evidence WHERE operation_id=?1)
 OR EXISTS(SELECT 1 FROM review_hosted_continuations WHERE child_operation=?1)`, operation).Scan(&sent)
	return sent, err
}

func (e *Engine) refileUnreadableTx(ctx context.Context, tx *sql.Tx, o Operation, result *refiledRequest) error {
	now := e.sampleExecutionTime()
	at, err := attemptRecordingStamp(ctx, tx, o, nil, now)
	if err != nil {
		return refuseRow(err)
	}
	recorded, _ := attemptRecordedTime(at)
	notBefore, paused, err := refiledWait(ctx, tx, o, recorded)
	if err != nil {
		return err
	}
	v := IntentLineage{RootOperationID: o.ID, PredecessorID: o.ID, IntentCreatedAt: o.CreatedAt, NotBefore: notBefore, Depth: 1, ReboundAt: at}
	// The damaged link, if that is what was lost, still says where the request
	// began, so an automatic request keeps its selection.
	var parentCLI, parentRetries int
	// Without the link nobody can tell who asked for the review, and an
	// automatic request must not turn into one that a person made.
	var linked bool
	if err = tx.QueryRowContext(ctx, `SELECT intent_predecessor_id IS NOT NULL FROM review_operations WHERE id=?`, o.ID).Scan(&linked); err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `SELECT l.root_operation_id,r.created_at,l.depth+1,l.cli_exhaustions,l.source_retries FROM review_intent_rebindings l JOIN review_operations r ON r.id=l.root_operation_id AND r.project_id=l.project_id JOIN review_operations o ON o.id=l.successor_operation_id AND o.pull_number=r.pull_number AND o.channel=r.channel AND o.actor_id=r.actor_id WHERE l.project_id=? AND l.successor_operation_id=?`, o.ProjectID, o.ID).Scan(&v.RootOperationID, &v.IntentCreatedAt, &v.Depth, &parentCLI, &parentRetries)
	if errors.Is(err, sql.ErrNoRows) {
		if linked {
			return refuseRow(waitUnavailable())
		}
	} else if err != nil {
		return err
	}
	var exhaustions, retries int
	if exhaustions, retries, err = usedIntentBudgets(ctx, tx, o.ID); err != nil {
		return err
	}
	v.CLIExhaustions, v.SourceRetries = min(3, parentCLI+exhaustions), parentRetries+retries
	if v.Depth > 1000 || v.SourceRetries > sourceRetryLimit {
		return refuseRow(waitUnavailable())
	}
	changed, err := tx.ExecContext(ctx, `UPDATE review_operations SET state='cancelled',reason=?,revision=revision+1,updated_at=? WHERE id=? AND revision=? AND state='queued' AND attempt_id=''`, unreadableWithdrawnReason, at, o.ID, o.Revision)
	if err != nil {
		return err
	}
	if n, err := changed.RowsAffected(); err != nil || n != 1 {
		if err == nil {
			err = conflict()
		}
		return err
	}
	_, revision, err := readConfiguration(ctx, tx, o.ProjectID)
	if err != nil {
		return refuseRow(err)
	}
	scope := core.Scope{ProjectID: o.ProjectID, PrincipalID: o.ActorID, WorkerID: o.WorkerID}
	receipt, err := e.enqueueRequestTx(ctx, tx, scope, Request{ExpectedConfigurationRevision: revision, PullNumber: o.PullNumber, Channel: o.Channel, HeadSHA: o.HeadSHA, AllowOutOfOrder: o.AllowOutOfOrder, OverrideFileLimit: o.OverrideFileLimit}, "")
	if err != nil {
		return err
	}
	v.SuccessorID = receipt.ID
	if _, err = tx.ExecContext(ctx, `UPDATE review_operations SET intent_predecessor_id=? WHERE id=?`, o.ID, receipt.ID); err != nil {
		return err
	}
	if err = insertIntentLineage(ctx, tx, o.ProjectID, v); err != nil {
		return err
	}
	if paused {
		if _, err = tx.ExecContext(ctx, `INSERT INTO review_operation_waits(operation_id,paused) VALUES(?,1)`, receipt.ID); err != nil {
			return err
		}
	}
	if err = core.AppendEvent(ctx, tx, scope, "review.intent_rebound", o.ID, o.Revision+1, map[string]string{"successor_operation_id": v.SuccessorID, "root_operation_id": v.RootOperationID, "reason": unreadableWithdrawnReason}); err != nil {
		return err
	}
	// Damage that the new request would meet again must not refile it forever.
	fresh, err := readOperation(ctx, tx, o.ProjectID, receipt.ID)
	if err != nil {
		return refuseRow(err)
	}
	if damaged, err := e.queuedRequestUnreadable(ctx, tx, fresh); err != nil {
		return err
	} else if damaged {
		return refuseRow(waitUnavailable())
	}
	*result = refiledRequest{successor: receipt.ID, notBefore: notBefore}
	return nil
}

// refiledWait keeps a wait that can still be read, and a person's pause even
// when the rest of the wait cannot be read.
func refiledWait(ctx context.Context, q EvidenceQuery, o Operation, now time.Time) (notBefore string, paused bool, err error) {
	if err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operation_waits WHERE operation_id=? AND paused=1)`, o.ID).Scan(&paused); err != nil {
		return "", false, err
	}
	lost := now.Add(unreadableCLIWait)
	if o.Channel == "hosted" {
		lost = now.Add(unreadableHostedWait)
	}
	wait, err := readOperationWait(ctx, q, o)
	var inherited *IntentLineage
	if err == nil {
		inherited, err = readIntentLineage(ctx, q, o.ProjectID, o.ID)
	}
	if storedRecordRefused(err) {
		return lost.UTC().Format(time.RFC3339Nano), paused, ctx.Err()
	}
	if err != nil {
		return "", paused, err
	}
	var due time.Time
	var floors []string
	if inherited != nil {
		floors = append(floors, inherited.NotBefore)
	}
	if wait != nil {
		floors = append(floors, wait.RetryNotBefore)
		if o.Channel == "hosted" {
			floors = append(floors, wait.hostedRetryNotBefore())
		}
		if wait.SourceRetry != nil {
			floors = append(floors, wait.SourceRetry.RetryNotBefore)
		}
	}
	for _, floor := range floors {
		if at, ok := attemptRecordedTime(floor); ok && at.After(due) {
			due = at
		}
	}
	if !due.After(now) {
		return "", paused, nil
	}
	return due.UTC().Format(time.RFC3339Nano), paused, nil
}

// refiledHostedWaitSQL selects the project wait that a refiled Hosted request
// took over from the one it replaced, latest first. Every PR waits with it.
func refiledHostedWaitSQL(project, now string) string {
	return `SELECT l.not_before FROM review_intent_rebindings l JOIN review_operations lp ON lp.id=l.predecessor_operation_id
	WHERE l.project_id=` + project + ` AND l.not_before<>'' AND rtrim(l.not_before,'Z')>rtrim(` + now + `,'Z') AND lp.channel='hosted' AND lp.state='cancelled' AND lp.reason='` + unreadableWithdrawnReason + `'
	ORDER BY rtrim(l.not_before,'Z') DESC LIMIT 1`
}

// refileReported tries once per report to put a held request right by itself.
// It returns what to say in the health issue, or "" when the hold stands.
func (e *Engine) refileReported(ctx context.Context, record unreadableRecord) string {
	if record.operation == "" || record.result {
		return ""
	}
	refiled, err := e.refileUnreadable(ctx, record.project, record.operation)
	if err != nil {
		slog.WarnContext(ctx, "Request with an unreadable record not filed again", "project_id", record.project, "pull_number", record.pull, "operation_id", record.operation, "error", err)
		return ""
	}
	if refiled.successor == "" {
		return ""
	}
	detail := fmt.Sprintf("FireController could not read a saved record of a waiting review request for PR #%d. It withdrew that request, which was never sent, and filed it again. ", record.pull)
	if refiled.notBefore != "" {
		detail += "The new one waits until " + refiled.notBefore + ". "
	}
	return detail + "Nobody needs to do anything. "
}
