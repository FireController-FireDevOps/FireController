package inbox

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	reportKind    = "report"
	questionKind  = "question"
	questionOpen  = "open"
	answered      = "answered"
	closed        = "closed"
	maxCloseBytes = 512
)

// Pending differs from the raw acknowledged flag for worker reports. The
// Controller's attention notices retain their existing receipt lifecycle.
var waitingDelivery = core.InboxWaitingSQL("m.")

// Wake counts require a receipt. Inbox pages must surface a missing one.
var deliveryPending = waitingDelivery + " AND m.outbox_state<>0"

// messageKindProjection pairs with scanFields. The last column marks a message
// written by a coordination import, a tool since removed: its sender was
// supplied by an importing administrator, not authenticated as a native send.
// Absence is not proof of a native send. The import tables are an optional
// later schema.
func messageKindProjection(imports bool) string {
	if !imports {
		return `m.kind,m.question_state,m.close_reason,0`
	}
	return `m.kind,m.question_state,m.close_reason,EXISTS(SELECT 1 FROM coordination_import_messages i WHERE i.project_id=m.project_id AND i.message_id=m.id)`
}

// importedMessagesInstalled reports whether the import tables are installed.
func importedMessagesInstalled(ctx context.Context, q queryer) (bool, error) {
	var installed bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='coordination_import_messages')`).Scan(&installed)
	return installed, err
}

type messageKindFields struct {
	Kind             string `json:"kind"`
	QuestionState    string `json:"question_state,omitempty"`
	CloseReason      string `json:"close_reason,omitempty"`
	HistoricalImport bool   `json:"historical_import,omitempty"`
}

func (m *messageKindFields) scanFields() []any {
	return []any{&m.Kind, &m.QuestionState, &m.CloseReason, &m.HistoricalImport}
}

func (m messageKindFields) valid(origin string) bool {
	if origin == "controller" && m.HistoricalImport {
		return false
	}
	switch m.Kind {
	case reportKind:
		return m.QuestionState == "" && m.CloseReason == ""
	case questionKind:
		return origin != "controller" && ((m.QuestionState == questionOpen || m.QuestionState == answered) && m.CloseReason == "" ||
			m.QuestionState == closed && cleanCloseReason(m.CloseReason))
	}
	return false
}

func cleanCloseReason(reason string) bool {
	return len(reason) <= maxCloseBytes && strings.TrimSpace(reason) != "" && utf8.ValidString(reason)
}

type recipientReceipt struct {
	conversation, recipient, origin, kind, questionState string
	seen, acknowledged                                   bool
	revision                                             int64
}

func loadRecipientReceipt(ctx context.Context, tx *sql.Tx, scope core.Scope, id string) (recipientReceipt, error) {
	var r recipientReceipt
	err := tx.QueryRowContext(ctx, `SELECT m.conversation_id,m.recipient_worker_id,m.origin_kind,m.kind,m.question_state,
 s.seen,s.acknowledged,s.revision FROM inbox_messages m LEFT JOIN inbox_recipient_state s
 ON s.project_id=m.project_id AND s.message_id=m.id AND s.worker_id=m.recipient_worker_id
 WHERE m.project_id=? AND m.id=?`, scope.ProjectID, id).Scan(&r.conversation, &r.recipient, &r.origin, &r.kind,
		&r.questionState, &r.seen, &r.acknowledged, &r.revision)
	if err != nil {
		return r, missing(err)
	}
	return r, nil
}

func (r recipientReceipt) change(ctx context.Context, tx *sql.Tx, scope core.Scope, id string, ack bool) (bool, error) {
	if (ack && r.acknowledged) || (!ack && r.seen) {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE inbox_recipient_state SET seen=1,acknowledged=?,revision=revision+1
 WHERE project_id=? AND message_id=? AND worker_id=?`, r.acknowledged || ack, scope.ProjectID, id, scope.WorkerID); err != nil {
		return false, err
	}
	payload := map[string]string{"conversation_id": r.conversation, "recipient_worker_id": scope.WorkerID}
	if r.origin == "controller" {
		payload["origin_kind"] = r.origin
	}
	event := "message.seen"
	if ack {
		event = "message.acknowledged"
	}
	return true, core.AppendEvent(ctx, tx, scope, event, id, r.revision+1, payload)
}

func (r recipientReceipt) resolveQuestion(ctx context.Context, tx *sql.Tx, scope core.Scope, id, state, reason string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET question_state=?,close_reason=? WHERE project_id=? AND id=?`,
		state, reason, scope.ProjectID, id); err != nil {
		return err
	}
	_, err := r.change(ctx, tx, scope, id, true)
	return err
}

func answerQuestions(ctx context.Context, tx *sql.Tx, scope core.Scope, conversation, sender string, through int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM inbox_messages WHERE project_id=? AND conversation_id=? AND sequence<=?
 AND sender_worker_id=? AND recipient_worker_id=? AND question_state='open' ORDER BY sequence`,
		scope.ProjectID, conversation, through, sender, scope.WorkerID)
	if err != nil {
		return err
	}
	ids, err := selectedIDs(rows)
	if err != nil {
		return err
	}
	for _, id := range ids {
		r, err := loadRecipientReceipt(ctx, tx, scope, id)
		if err != nil {
			return err
		}
		if err := r.resolveQuestion(ctx, tx, scope, id, answered, ""); err != nil {
			return err
		}
	}
	return nil
}

func selectedIDs(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (h *handler) markReadReports(req *http.Request, scope core.Scope, messages []message) error {
	if req.Method != http.MethodGet || scope.WorkerID == "" {
		return nil
	}
	var ids []string
	for _, m := range messages {
		if m.RecipientWorkerID == scope.WorkerID && m.Kind == reportKind && m.OriginKind != "controller" && m.unseen {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	err := h.store.WriteAfterRead(req.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		for _, id := range ids {
			r, err := loadRecipientReceipt(ctx, tx, scope, id)
			var failure *core.Error
			if errors.As(err, &failure) && failure.Code == "not_found" {
				continue
			}
			if err != nil {
				return err
			}
			// A concurrent retirement may have forwarded the report.
			if r.recipient == scope.WorkerID {
				if _, err := r.change(ctx, tx, scope, id, false); err != nil {
					return err
				}
			}
		}
		return nil
	})
	var refusal *core.Error
	if errors.As(err, &refusal) && (refusal.Code == "forbidden" || refusal.Code == "project_archived") {
		return nil
	}
	return err
}
