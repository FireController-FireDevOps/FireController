package jobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"sort"
	"strconv"
	"time"
)

func conversionID(project, job string, kind int, id string) string {
	sum := sha256.Sum256([]byte(project + "\x00" + job + "\x00" + strconv.Itoa(kind) + "\x00" + id))
	return "job_progress_" + hex.EncodeToString(sum[:16])
}

// Bound storage reads by SQLite encoding width while keeping the decoded
// checkpoint and progress limits below unchanged.
func storePreparedCheckpointProgress(ctx context.Context, tx *sql.Tx, j job, id string) error {
	row := tx.QueryRowContext(ctx, `SELECT sequence,id,project_id,job_id,job_revision,actor_id,worker_id,
 CASE WHEN typeof(done)='text' AND octet_length(done)<=8192*octet_length('a') THEN done END,
 CASE WHEN typeof(next)='text' AND octet_length(next)<=8192*octet_length('a') THEN next END,
 CASE WHEN typeof(blocker)='text' AND octet_length(blocker)<=4096*octet_length('a') THEN blocker END,
 CASE WHEN typeof(evidence_json)='text' AND octet_length(evidence_json)<=65536*octet_length('a') THEN evidence_json END,created_at
 FROM job_checkpoints WHERE project_id=? AND job_id=? AND id=?`, j.ProjectID, j.ID, id)
	cp, err := scanCheckpoint(row)
	if err != nil {
		return err
	}
	current := progress{Summary: cp.Done, Next: cp.Next, Blocker: cp.Blocker, Evidence: cp.Evidence}
	if !validContextCheckpoint(cp, j) || !validPrimaryID(cp.ActorID) ||
		cp.WorkerID != "" && !validPrimaryID(cp.WorkerID) || !validProgress(current) {
		return progressUnavailable()
	}
	j.Revision = cp.JobRevision
	return storeProgress(ctx, tx, j, current, conversionID(j.ProjectID, j.ID, 0, id), cp.ActorID, cp.WorkerID, cp.CreatedAt)
}

// Prepared imports have at most one hundred checkpoints and retain their source
// order in the archive while deriving canonical progress in actual time order.
func seedPreparedProgress(ctx context.Context, tx *sql.Tx, j job, ids []string, checkpoints []PreparedCheckpoint) error {
	if err := seedEmptyProgress(ctx, tx, j); err != nil {
		return err
	}
	type checkpointKey struct {
		at time.Time
		id string
	}
	keys := make([]checkpointKey, len(ids))
	for i, id := range ids {
		at, err := time.Parse(time.RFC3339Nano, checkpoints[i].CreatedAt)
		if err != nil {
			return preparedJobInvalid()
		}
		keys[i] = checkpointKey{at: at, id: id}
	}
	sort.Slice(keys, func(i, j int) bool {
		if !keys[i].at.Equal(keys[j].at) {
			return keys[i].at.Before(keys[j].at)
		}
		return keys[i].id < keys[j].id
	})
	for _, k := range keys {
		if err := storePreparedCheckpointProgress(ctx, tx, j, k.id); err != nil {
			return err
		}
	}
	return nil
}
