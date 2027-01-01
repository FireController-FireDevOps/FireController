package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

// Only the worker's current Codex claim can bind a hold to a recipient.
// A pause has its own, stronger notice.
const codexClaims = ` FROM worker_wake_locations l
 LEFT JOIN worker_pause_state p ON p.project_id=l.project_id AND p.worker_id=l.worker_id
 LEFT JOIN worker_retirements r ON r.project_id=l.project_id AND r.worker_id=l.worker_id
 WHERE l.project_id=? AND l.kind='codex' AND coalesce(p.paused,0)=0 AND r.worker_id IS NULL`

func CodexWorkers(ctx context.Context, tx *sql.Tx, project, host string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT l.worker_id"+codexClaims+" AND lower(l.host)=? ORDER BY l.worker_id", project, host)
	if err != nil {
		return nil, err
	}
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

// CodexHold returns the expiry of a confirmed hold and the expected
// recovery, if known. An unavailable health reading is never a warning.
func CodexHold(ctx context.Context, tx *sql.Tx, project, worker string) (int64, int64) {
	record := WorkerComputer(ctx, tx, project, worker)
	if until := record.HoldUntil(time.Now()); until != 0 {
		return until, record.Codex.Expected
	}
	return 0, 0
}

// WorkerComputer returns no reading for an unavailable helper or a worker
// without a current Codex chat.
func WorkerComputer(ctx context.Context, tx *sql.Tx, project, worker string) computers.Record {
	if worker == "" {
		return computers.Record{}
	}
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT (SELECT record_json FROM computers c WHERE c.project_id=l.project_id AND c.host=lower(l.host))`+codexClaims+" AND l.worker_id=?", project, worker).Scan(&raw)
	var record computers.Record
	if err != nil || json.Unmarshal([]byte(raw), &record) != nil {
		return computers.Record{}
	}
	return record
}

// WithUsageNotice adds a live hint after a send, including a retry. Storing
// it with the idempotency receipt would keep saying a recovered worker is out.
// Failure to check health must never turn a delivered message into a failure.
func (s *Store) WithUsageNotice(r *http.Request, scope Scope, worker string, receipt json.RawMessage) json.RawMessage {
	if r.Header.Get(workerNoticeHeader) != "1" {
		return receipt
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(receipt, &fields) != nil || fields["worker_notice"] != nil {
		return receipt
	}
	if id, ok := fields["recipient_worker_id"]; ok && json.Unmarshal(id, &worker) != nil {
		return receipt
	}
	if worker == "" || worker == scope.WorkerID {
		return receipt
	}
	var until, expected int64
	err := s.ReadForWrite(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		until, expected = CodexHold(ctx, tx, scope.ProjectID, worker)
		return nil
	})
	if err != nil || until == 0 {
		return receipt
	}
	message := "Codex is out of usage."
	if expected != 0 {
		message += " Expected back at " + time.Unix(expected, 0).UTC().Format("15:04 UTC on 2 Jan 2006") + "."
	}
	message += " Your message waits in the inbox. The worker will wake when usage returns."
	fields["worker_notice"], _ = json.Marshal(WorkerNotice{WorkerID: worker, State: "out_of_usage", Message: message})
	out, err := json.Marshal(fields)
	if err != nil {
		return receipt
	}
	return out
}
