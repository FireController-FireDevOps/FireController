package jobs

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/benhook1013/FireController/internal/core"
)

// Assignment attention is committed with ownership, without manufacturing an
// inbox message or notifying the worker who just performed the change.
func appendAssignmentEvents(ctx context.Context, tx *sql.Tx, scope core.Scope, previousWorker string, next job) error {
	if previousWorker == next.WorkerID ||
		(previousWorker == "" || previousWorker == scope.WorkerID) && (next.WorkerID == "" || next.WorkerID == scope.WorkerID) {
		return nil
	}
	if scope.WorkerID != "" {
		if err := core.ValidateAssignmentWorkerAttribution(scope.WorkerID); err != nil {
			return err
		}
	}
	// The admitted scope owns sender attribution. The caller passes the
	// prior owner captured before its guarded write, or absence on creation.
	// Stage one immutable transition before either event; a failed event
	// insert rolls back this row, history, ownership, and receipt together.
	sender := core.AssignmentNoticeSender(scope.WorkerID, previousWorker, next.WorkerID)
	if _, err := tx.ExecContext(ctx, `INSERT INTO job_assignment_provenance
 (project_id,job_id,revision,actor_principal_id,actor_worker_id,previous_worker_id,next_worker_id,sender_omitted)
 VALUES(?,?,?,?,NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),?)`,
		scope.ProjectID, next.ID, next.Revision, scope.PrincipalID, scope.WorkerID, previousWorker, next.WorkerID, scope.WorkerID != "" && sender == ""); err != nil {
		return core.NormalizeStorageError(err)
	}
	for _, change := range []struct{ kind, worker string }{{"job.unassigned", previousWorker}, {"job.assigned", next.WorkerID}} {
		if change.worker == "" || change.worker == scope.WorkerID {
			continue
		}
		payload := struct {
			RecipientWorkerID string `json:"recipient_worker_id"`
			SenderWorkerID    string `json:"sender_worker_id,omitempty"`
		}{change.worker, sender}
		if err := core.AppendEvent(ctx, tx, scope, change.kind, next.ID, next.Revision, payload); err != nil {
			return err
		}
	}
	return nil
}

// appendReadyEvent tells a different assigned worker that work is active and
// newly ready for them, without changing assignment provenance or messaging.
func appendReadyEvent(ctx context.Context, tx *sql.Tx, scope core.Scope, previousWorker, previousStatus string, next job) error {
	if next.Status != "active" || next.WorkerID == "" || next.WorkerID == scope.WorkerID ||
		(previousStatus == "active" && previousWorker == next.WorkerID) {
		return nil
	}
	payload := map[string]string{"recipient_worker_id": next.WorkerID}
	if sender := core.AssignmentNoticeSender(scope.WorkerID, next.WorkerID); sender != "" {
		payload["sender_worker_id"] = sender
	}
	if data, _ := json.Marshal(payload); len(data) > core.MaxEventPayloadBytes {
		// A retained owner may not fit even without a sender. Preserve the
		// job transition rather than truncating its identity or blocking it.
		return nil
	}
	return core.AppendEvent(ctx, tx, scope, "job.ready", next.ID, next.Revision, payload)
}
