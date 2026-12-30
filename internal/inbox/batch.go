package inbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// MaxBatchReceipts bounds one batch receipt change.
const MaxBatchReceipts = 500

type batchReceipt struct {
	Changed    int      `json:"changed"`
	Unchanged  int      `json:"unchanged"`
	IDs        []string `json:"ids"`
	Skipped    int      `json:"skipped,omitempty"`
	SkippedIDs []string `json:"skipped_ids,omitempty"`
	// More is true when "through" matched more pending messages than one call
	// changes; repeat the same call with a new key to continue.
	More    bool   `json:"more"`
	Outcome string `json:"outcome"`
}

func (h *handler) seenBatch(w http.ResponseWriter, r *http.Request) { h.transitionBatch(w, r, false) }
func (h *handler) ackBatch(w http.ResponseWriter, r *http.Request)  { h.transitionBatch(w, r, true) }

// transitionBatch marks many of the bound worker's own messages seen or
// acknowledged in one transaction: an explicit list of message IDs, or every
// pending message up to and including through_message_id in delivery order.
func (h *handler) transitionBatch(w http.ResponseWriter, r *http.Request, ack bool) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var request struct {
		MessageIDs       []string `json:"message_ids,omitempty"`
		ThroughMessageID string   `json:"through_message_id,omitempty"`
	}
	if err := core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	if !cleanID(scope.WorkerID) {
		core.WriteError(w, core.Fail("validation_failed", "Select the recipient worker with X-FC-Worker.", http.StatusBadRequest))
		return
	}
	byList := len(request.MessageIDs) > 0
	if byList == (request.ThroughMessageID != "") || len(request.MessageIDs) > MaxBatchReceipts {
		core.WriteError(w, core.Fail("validation_failed", "Give either message_ids (1 to 500) or through_message_id.", http.StatusBadRequest))
		return
	}
	seenIDs := map[string]bool{}
	for _, id := range request.MessageIDs {
		if !cleanID(id) || seenIDs[id] {
			core.WriteError(w, core.Fail("validation_failed", "List distinct message IDs.", http.StatusBadRequest))
			return
		}
		seenIDs[id] = true
	}
	if !byList && !cleanID(request.ThroughMessageID) {
		core.WriteError(w, core.Fail("validation_failed", "through_message_id must be a message ID.", http.StatusBadRequest))
		return
	}
	operation, outcome := "messages.seen_batch", "seen"
	if ack {
		operation, outcome = "messages.ack_batch", "acknowledged"
	}
	key, err := mutationKey(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	result, err := h.store.Mutate(r.Context(), scope, core.Mutation{Operation: operation, Target: scope.WorkerID, Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		value := batchReceipt{IDs: []string{}, Outcome: outcome}
		ids := request.MessageIDs
		if !byList {
			var through int64
			var recipient string
			if err := tx.QueryRowContext(ctx, `SELECT sequence,recipient_worker_id FROM inbox_messages WHERE project_id=? AND id=?`, scope.ProjectID, request.ThroughMessageID).Scan(&through, &recipient); err != nil {
				return nil, missing(err)
			}
			if recipient != scope.WorkerID {
				return nil, core.Fail("forbidden", "Only the message recipient can change receipt state.", http.StatusForbidden)
			}
			column := "seen"
			if ack {
				column = "acknowledged"
			}
			rows, err := tx.QueryContext(ctx, `SELECT m.id,count(*) OVER() FROM inbox_messages m
 WHERE m.project_id=? AND m.recipient_worker_id=? AND m.sequence<=? AND m.question_state='open' ORDER BY m.sequence LIMIT ?`,
				scope.ProjectID, scope.WorkerID, through, MaxBatchReceipts)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id, &value.Skipped); err != nil {
					rows.Close()
					return nil, err
				}
				value.SkippedIDs = append(value.SkippedIDs, id)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return nil, err
			}
			rows, err = tx.QueryContext(ctx, `SELECT m.id FROM inbox_messages m JOIN inbox_recipient_state s ON s.project_id=m.project_id AND s.message_id=m.id AND s.worker_id=?
 WHERE m.project_id=? AND m.recipient_worker_id=? AND m.sequence<=? AND m.question_state<>'open' AND s.`+column+`=0 ORDER BY m.sequence LIMIT ?`,
				scope.WorkerID, scope.ProjectID, scope.WorkerID, through, MaxBatchReceipts+1)
			if err != nil {
				return nil, err
			}
			ids, err = selectedIDs(rows)
			if err != nil {
				return nil, err
			}
			if len(ids) > MaxBatchReceipts {
				ids, value.More = ids[:MaxBatchReceipts], true
			}
		}
		for _, id := range ids {
			delivery, err := loadRecipientReceipt(ctx, tx, scope, id)
			if err != nil {
				return nil, err
			}
			if delivery.recipient != scope.WorkerID {
				return nil, core.Fail("forbidden", "Only the message recipient can change receipt state: "+id, http.StatusForbidden)
			}
			if delivery.questionState == questionOpen {
				value.Skipped++
				value.SkippedIDs = append(value.SkippedIDs, id)
				continue
			}
			changed, err := delivery.change(ctx, tx, scope, id, ack)
			if err != nil {
				return nil, err
			}
			if changed {
				value.Changed++
				value.IDs = append(value.IDs, id)
			} else {
				value.Unchanged++
			}
		}
		return value, nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
}
