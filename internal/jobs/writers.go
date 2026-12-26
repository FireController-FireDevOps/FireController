package jobs

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// jobWritersHeader asks for created_by and instructions_by. Older clients
// refuse fields and writers they don't know, so they are only sent when asked
// for. Version 2 names the coordinator; version 1 clients get neither field.
const jobWritersHeader = "X-FC-Job-Writers"

func wantsJobWriters(r *http.Request) bool { return r.Header.Get(jobWritersHeader) == "2" }

// jobWriter is a record of who acted, not proof of authority.
type jobWriter struct {
	Writer   string `json:"writer"`
	WorkerID string `json:"worker_id,omitempty"`
}

// readBriefWriter returns the worker that last changed the brief, or "" when
// it was not recorded. The event for each revision carries it forward, so a
// revision written by an older build reads as not recorded instead of stale.
func readBriefWriter(ctx context.Context, q queryer, item job) (string, error) {
	return eventWorker(ctx, q, `SELECT json_extract(payload_json,CASE event_type WHEN 'job.created' THEN '$.creator_worker_id' ELSE '$.brief_writer_worker_id' END)
		FROM events WHERE project_id=? AND resource_id=? AND revision=? AND event_type IN ('job.created','job.updated') LIMIT 1`, item.ProjectID, item.ID, item.Revision)
}

func eventWorker(ctx context.Context, q queryer, query string, args ...any) (string, error) {
	var worker sql.NullString
	if err := q.QueryRowContext(ctx, query, args...).Scan(&worker); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return worker.String, nil
}

func readJobWriters(ctx context.Context, tx *sql.Tx, item job) (created, instructions *jobWriter, err error) {
	creator, err := eventWorker(ctx, tx, `SELECT json_extract(payload_json,'$.creator_worker_id')
		FROM events WHERE project_id=? AND resource_id=? AND event_type='job.created' AND revision=1`, item.ProjectID, item.ID)
	if err != nil {
		return nil, nil, err
	}
	brief, err := readBriefWriter(ctx, tx, item)
	if err != nil {
		return nil, nil, err
	}
	coordinator, err := inbox.RoleHolder(ctx, tx, item.ProjectID, inbox.RoleCoordinator)
	if err != nil {
		return nil, nil, err
	}
	return describeWriter(creator, coordinator), describeWriter(brief, coordinator), nil
}

func describeWriter(worker, coordinator string) *jobWriter {
	switch worker {
	case "":
		return &jobWriter{Writer: "unknown"}
	case coordinator:
		return &jobWriter{Writer: "coordinator", WorkerID: worker}
	}
	return &jobWriter{Writer: "other_worker", WorkerID: worker}
}
