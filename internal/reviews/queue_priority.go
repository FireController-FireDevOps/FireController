package reviews

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const QueuePrioritySchema = `CREATE TABLE review_queue_priority (project_id TEXT PRIMARY KEY NOT NULL REFERENCES projects(id),revision INTEGER NOT NULL CHECK(revision>0),pulls_json TEXT NOT NULL)`

type QueuePriority struct {
	ProjectID     string  `json:"project_id"`
	Revision      int64   `json:"revision"`
	PriorityPulls []int64 `json:"priority_pulls"`
}

func ValidPriorityPulls(pulls []int64) bool {
	if pulls == nil || len(pulls) > 100 {
		return false
	}
	for i, pull := range pulls {
		if pull <= 0 || pull > 2147483647 || i > 0 && pull <= pulls[i-1] {
			return false
		}
	}
	return true
}

func unavailableQueuePriority() error {
	return core.Fail("storage_unavailable", "Stored review queue priority is unavailable.", 503)
}

func decodeQueuePriority(result *QueuePriority, raw sql.NullString) error {
	if !raw.Valid {
		return unavailableQueuePriority()
	}
	return decodeQueuePriorityJSON(result, raw.String)
}

func decodeQueuePriorityJSON(result *QueuePriority, raw string) error {
	if result.Revision < 1 || len(raw) > 1200 || json.Unmarshal([]byte(raw), &result.PriorityPulls) != nil || !ValidPriorityPulls(result.PriorityPulls) {
		return unavailableQueuePriority()
	}
	canonical, _ := json.Marshal(result.PriorityPulls)
	if string(canonical) != raw {
		return unavailableQueuePriority()
	}
	return nil
}

func ReadQueuePriority(ctx context.Context, tx *sql.Tx, project string) (QueuePriority, error) {
	result := QueuePriority{ProjectID: project, PriorityPulls: []int64{}}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='review_queue_priority')`).Scan(&exists); err != nil || !exists {
		return result, err
	}
	var raw sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT revision,CASE WHEN typeof(pulls_json)='text' AND length(CAST(pulls_json AS BLOB))<=1200 THEN pulls_json END FROM review_queue_priority WHERE project_id=?`, project).Scan(&result.Revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	err = decodeQueuePriority(&result, raw)
	return result, err
}

func ValidateQueuePrioritySnapshot(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,revision,CASE WHEN typeof(pulls_json)='text' AND length(CAST(pulls_json AS BLOB))<=1200 THEN pulls_json END FROM review_queue_priority`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var result QueuePriority
		var raw sql.NullString
		if err := rows.Scan(&result.ProjectID, &result.Revision, &raw); err != nil {
			return err
		}
		if err := decodeQueuePriority(&result, raw); err != nil {
			return err
		}
	}
	return rows.Err()
}

func markPriorityNodes(nodes []queueNode, priority QueuePriority) {
	for i := range nodes {
		_, nodes[i].priority = slices.BinarySearch(priority.PriorityPulls, nodes[i].number)
	}
}

// queuePriorityHeader opts a read into the Priority fields. Strict older
// clients reject fields they do not know.
const queuePriorityHeader = "X-FC-Queue-Priority"

// queuePriorityFacts is the current Priority state of the project, even when
// the PR facts come from an older snapshot. The zero value marks nothing.
type queuePriorityFacts struct {
	marked   []int64
	promoted map[int64]bool
}

func (f queuePriorityFacts) of(number int64) (marked, promoted bool) {
	_, marked = slices.BinarySearch(f.marked, number)
	return marked, f.promoted[number]
}

func readQueuePriorityFacts(ctx context.Context, tx *sql.Tx, r *http.Request, project, snapshot string) (queuePriorityFacts, error) {
	var facts queuePriorityFacts
	if r.Header.Get(queuePriorityHeader) != "v1" {
		return facts, nil
	}
	priority, err := ReadQueuePriority(ctx, tx, project)
	if err != nil || len(priority.PriorityPulls) == 0 {
		return facts, err
	}
	facts.marked = priority.PriorityPulls
	mode, _, _, err := queueSortingConfiguration(ctx, tx, project)
	if err != nil || mode != "auto" {
		return facts, err // Manual order ignores the marks.
	}
	nodes, repository, err := readQueueNodes(ctx, tx, project, snapshot)
	if err != nil {
		return facts, err
	}
	markPriorityNodes(nodes, priority)
	ordered, _, _ := topologyOrders(nodes, repository)
	facts.promoted = promotedPulls(ordered)
	return facts, nil
}

func promotedPulls(ordered []queueNode) map[int64]bool {
	promoted := map[int64]bool{}
	for _, n := range ordered {
		if n.promoted {
			promoted[n.number] = true
		}
	}
	return promoted
}
