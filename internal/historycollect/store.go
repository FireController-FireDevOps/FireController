package historycollect

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"regexp"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

type Operation struct {
	ID           string    `json:"id"`
	ProjectID    string    `json:"project_id"`
	RepositoryID int64     `json:"repository_id"`
	State        string    `json:"state"`
	Revision     int64     `json:"revision"`
	Reason       string    `json:"reason"`
	Selection    Selection `json:"selection"`
	Position     Position  `json:"position"`
	PassNumber   int64     `json:"pass_number"`
	PageCount    int64     `json:"page_count"`
	RecordCount  int64     `json:"record_count"`
	CreatedAt    string    `json:"created_at"`
	UpdatedAt    string    `json:"updated_at"`
}

type retainedOperation struct {
	Operation
	actor, worker, fingerprint string
}

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var operationPattern = regexp.MustCompile(`^history_collection_[0-9a-f]{32}$`)

func storageError() error {
	return core.Fail("storage_unavailable", "Stored history collection is unavailable.", 500)
}
func missing() error {
	return core.Fail("not_found", "The selected collection is unavailable.", 404)
}

const (
	maxPendingCollections = 64
	maxPendingPerProject  = 16
)

func readOperation(ctx context.Context, tx *sql.Tx, project, id string) (retainedOperation, error) {
	var r retainedOperation
	var selection, position string
	err := tx.QueryRowContext(ctx, `SELECT id,project_id,repository_id,actor_id,worker_id,reader_fingerprint,selection_json,state,revision,reason,position_json,pass_number,page_count,record_count,created_at,updated_at FROM history_collections WHERE project_id=? AND id=?`, project, id).Scan(&r.ID, &r.ProjectID, &r.RepositoryID, &r.actor, &r.worker, &r.fingerprint, &selection, &r.State, &r.Revision, &r.Reason, &position, &r.PassNumber, &r.PageCount, &r.RecordCount, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, missing()
	}
	if err != nil {
		return r, err
	}
	if len(selection) > 4096 || len(position) > 256 || strictjson.Decode([]byte(selection), &r.Selection) != nil || strictjson.Decode([]byte(position), &r.Position) != nil {
		return r, storageError()
	}
	if _, err := Normalize(r.Selection); err != nil || !validPosition(r.Selection, r.Position) || r.Revision < 1 || r.PassNumber < 1 || r.PageCount < 0 || r.RecordCount < 0 || !digestPattern.MatchString(r.fingerprint) {
		return r, storageError()
	}
	switch r.State {
	case "queued", "running", "paused", "completed", "canceled":
	default:
		return r, storageError()
	}
	return r, nil
}

// Terminal collections never advance again and may consume the last revision.
func terminalCollectionState(state string) bool {
	return state == "completed" || state == "canceled"
}

func collectionRevisionHasHeadroom(revision int64, nextState string) bool {
	return revision < math.MaxInt64 && (terminalCollectionState(nextState) || revision < math.MaxInt64-1)
}

func collectionRevisionRecoverable(revision int64, state string, page int64) bool {
	return (state != "running" && (state != "queued" || page <= 1)) || collectionRevisionHasHeadroom(revision, "queued")
}
