package inbox

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const retirementPending = ` FROM inbox_messages m
 LEFT JOIN inbox_recipient_state r ON r.project_id=m.project_id AND r.message_id=m.id AND r.worker_id=m.recipient_worker_id
 WHERE m.project_id=? AND m.recipient_worker_id=? AND (` + deliveryPending + ` OR m.outbox_state=0)`

// RetirementPendingMessages reports the exact count and a bounded set of IDs.
func RetirementPendingMessages(ctx context.Context, tx *sql.Tx, project, worker string) (*sql.Rows, error) {
	return tx.QueryContext(ctx, `SELECT m.id,count(*) OVER()`+retirementPending+` ORDER BY m.id LIMIT 20`, project, worker)
}

// ForwardOnRetirement moves pending messages inside the retirement transaction.
// A fresh receipt gets the next revision so historic events still have meaning.
func ForwardOnRetirement(ctx context.Context, tx *sql.Tx, scope core.Scope, worker string) error {
	rows, err := tx.QueryContext(ctx, `SELECT m.id,m.conversation_id,COALESCE(m.sender_worker_id,''),m.origin_kind,r.seen,r.revision`+retirementPending+` ORDER BY m.sequence`, scope.ProjectID, worker)
	if err != nil {
		return err
	}
	type delivery struct {
		id, conversation, sender, origin string
		seen                             bool
		revision                         int64
	}
	var pending []delivery
	for rows.Next() {
		var item delivery
		if err = rows.Scan(&item.id, &item.conversation, &item.sender, &item.origin, &item.seen, &item.revision); err != nil {
			break
		}
		pending = append(pending, item)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil || len(pending) == 0 {
		return err
	}

	recipient := scope.WorkerID
	if recipient == "" || recipient == worker {
		recipient, _, err = resolveRecipient(ctx, tx, scope.ProjectID, ContactRecipient)
		if err != nil {
			return err
		}
		if recipient == worker {
			return core.Fail("no_role_holder", "Choose another active project contact before retiring this worker with messages to forward.", http.StatusConflict)
		}
	}
	if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, recipient); err != nil {
		return err
	}

	for _, item := range pending {
		if _, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET recipient_worker_id=? WHERE project_id=? AND id=?`, recipient, scope.ProjectID, item.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE inbox_recipient_state SET worker_id=?,seen=0,revision=revision+1 WHERE project_id=? AND message_id=? AND worker_id=?`, recipient, scope.ProjectID, item.id, worker); err != nil {
			return err
		}
		payload := map[string]any{
			"conversation_id": item.conversation, "sender_worker_id": item.sender, "recipient_worker_id": recipient,
			"forwarded_from_worker_id": worker, "forwarded_by_worker_id": scope.WorkerID, "previously_seen": item.seen,
		}
		if item.origin == "controller" {
			payload["origin_kind"] = item.origin
		}
		if err := core.AppendEvent(ctx, tx, scope, "message.sent", item.id, item.revision+1, payload); err != nil {
			return err
		}
	}
	return nil
}

// Every delivery after the initial send is a retirement forwarding. The event
// retains the former recipient, actor and receipt for audit and snapshot proof.
const forwardingEvent = `event_type='message.sent' AND revision>1`

// originalRecipientSQL addresses immutable delivery provenance using a trusted
// inbox_messages alias. Imported graph proof uses the original participants.
func originalRecipientSQL(alias string) string {
	return `COALESCE((SELECT json_extract(payload_json,'$.forwarded_from_worker_id') FROM events
	 WHERE project_id=` + alias + `.project_id AND resource_id=` + alias + `.id AND ` + forwardingEvent +
		` ORDER BY revision LIMIT 1),` + alias + `.recipient_worker_id)`
}

const latestForwardingJoin = ` LEFT JOIN events f ON f.sequence=(
 SELECT sequence FROM events WHERE ` + forwardingEvent + ` AND project_id=m.project_id AND resource_id=m.id ORDER BY revision DESC LIMIT 1)`

const forwardingProjection = `COALESCE(json_extract(f.payload_json,'$.forwarded_from_worker_id'),''),COALESCE(json_extract(f.payload_json,'$.forwarded_by_worker_id'),''),COALESCE(f.actor_id,'')`

type retirementForward struct {
	FromWorkerID  string `json:"from_worker_id"`
	ActorWorkerID string `json:"actor_worker_id,omitempty"`
	ActorID       string `json:"actor_id"`
}

func (f *retirementForward) marker() *retirementForward {
	if f.FromWorkerID == "" {
		return nil
	}
	return f
}
