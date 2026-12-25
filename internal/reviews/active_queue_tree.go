package reviews

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/FireController-FireDevOps/FireController/internal/reviewqueueprojection"
)

func projectionNodeReader(ctx context.Context, q HistoryQuery, project string) reviewqueueprojection.SQLTree {
	return reviewqueueprojection.SQLTree{Context: ctx, Project: project, Query: q}
}
func projectionNodeWriter(ctx context.Context, tx activeQueueProjectionWriter, project string) reviewqueueprojection.SQLTree {
	s := projectionNodeReader(ctx, tx, project)
	s.Writer = tx
	return s
}

func stageActiveQueueTree(ctx context.Context, tx activeQueueProjectionWriter, project, snapshot, version string, pairs []activeQueuePair) error {
	var priorRoot []byte
	err := tx.QueryRowContext(ctx, `SELECT r.root_id FROM review_active_queue_snapshots a
 JOIN review_active_queue_roots r USING(project_id,version_id)
 WHERE a.project_id=?1 AND a.snapshot_revision<(
  SELECT revision FROM review_snapshots WHERE project_id=?1 AND snapshot_id=?2)
 ORDER BY a.snapshot_revision DESC LIMIT 1`, project, snapshot).Scan(&priorRoot)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	prior, err := reviewqueueprojection.RootID(priorRoot)
	if err != nil {
		return err
	}
	s := projectionNodeWriter(ctx, tx, project)
	result, err := tx.ExecContext(ctx, `INSERT INTO review_active_queue_versions(project_id,id,member_count)
 VALUES(?,?,?) ON CONFLICT(project_id,id) DO NOTHING`, project, version, len(pairs))
	if err != nil {
		return err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return err
	}
	switch inserted {
	case 1:
		root, err := reviewqueueprojection.BuildTree(ctx, s, prior, pairs)
		if err != nil {
			return err
		}
		if err := s.PutRoot(version, root); err != nil {
			return err
		}
	case 0:
		var count int
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT member_count,gc_pending FROM review_active_queue_versions
   WHERE project_id=? AND id=?`, project, version).Scan(&count, &pending); err != nil {
			return err
		}
		actual, err := readTreeQueueVersion(ctx, tx, project, version, -1, len(pairs)+1)
		if err != nil {
			return err
		}
		if count != len(pairs) || !slices.Equal(actual, pairs) {
			return historyInconsistent()
		}
		if pending {
			res, err := tx.ExecContext(ctx, `UPDATE review_active_queue_versions SET gc_pending=0
    WHERE project_id=?1 AND id=?2 AND gc_pending=1 AND NOT EXISTS(
     SELECT 1 FROM review_active_queue_snapshots WHERE project_id=?1 AND version_id=?2)`, project, version)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return historyInconsistent()
			}
		}
	default:
		return historyInconsistent()
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO review_active_queue_snapshots(project_id,snapshot_id,version_id,snapshot_revision)
 SELECT project_id,snapshot_id,?,revision FROM review_snapshots WHERE project_id=? AND snapshot_id=?`, version, project, snapshot)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return historyInconsistent()
	}
	return nil
}

func readTreeQueueVersion(ctx context.Context, q HistoryQuery, project, version string, position, limit int) ([]activeQueuePair, error) {
	s := projectionNodeReader(ctx, q, project)
	root, err := s.Root(version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, historyInconsistent()
	}
	if err != nil {
		return nil, err
	}
	var count uint64
	if err := q.QueryRowContext(ctx, `SELECT member_count FROM review_active_queue_versions WHERE project_id=? AND id=?`, project, version).Scan(&count); err != nil {
		return nil, err
	}
	if err := reviewqueueprojection.CheckRoot(s, root, count); err != nil {
		return nil, err
	}
	return reviewqueueprojection.ReadTree(s, root, position, limit)
}

func activeQueueProjectionRank(ctx context.Context, q HistoryQuery, project, version string, position int) (int, error) {
	s := projectionNodeReader(ctx, q, project)
	root, err := s.Root(version)
	if err != nil {
		return 0, err
	}
	count, err := reviewqueueprojection.PrefixCount(s, root, position)
	if count > uint64(^uint(0)>>1) {
		return 0, historyInconsistent()
	}
	return int(count), err
}

func validateActiveQueueTreeVersionDigest(ctx context.Context, q HistoryQuery, project, version string, count int64) error {
	if count < 0 || count >= int64(^uint(0)>>1) {
		return historyInconsistent()
	}
	pairs, err := readTreeQueueVersion(ctx, q, project, version, -1, int(count)+1)
	if err != nil {
		return err
	}
	if int64(len(pairs)) != count {
		return historyInconsistent()
	}
	data, err := json.Marshal(pairs)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != version {
		return historyInconsistent()
	}
	return nil
}

// Validate V3's physical graph independently of snapshot facts. The version
// digest and eligible comparison are then checked by the shared image walker.
func validateActiveQueueTreeImage(ctx context.Context, q HistoryQuery) error {
	var inconsistent bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_active_queue_positions)
 OR EXISTS(SELECT 1 FROM review_active_queue_versions v
  WHERE NOT EXISTS(SELECT 1 FROM review_active_queue_roots r WHERE (r.project_id,r.version_id)=(v.project_id,v.id)))
 OR EXISTS(SELECT 1 FROM review_active_queue_nodes n
  WHERE NOT EXISTS(SELECT 1 FROM review_active_queue_roots r WHERE (r.project_id,r.root_id)=(n.project_id,n.id))
   AND NOT EXISTS(SELECT 1 FROM review_active_queue_nodes p WHERE (p.project_id,p.left_id)=(n.project_id,n.id))
   AND NOT EXISTS(SELECT 1 FROM review_active_queue_nodes p WHERE (p.project_id,p.right_id)=(n.project_id,n.id))
   AND NOT EXISTS(SELECT 1 FROM review_active_queue_node_gc g WHERE (g.project_id,g.node_id)=(n.project_id,n.id)))`).Scan(&inconsistent)
	if err != nil {
		return err
	}
	if inconsistent {
		return historyInconsistent()
	}
	type key struct {
		project string
		id      []byte
	}
	last := key{id: []byte{}}
	for {
		rows, err := q.QueryContext(ctx, `SELECT project_id,id FROM review_active_queue_nodes
   WHERE (project_id,id)>(?,?) ORDER BY project_id,id LIMIT 32`, last.project, last.id)
		if err != nil {
			return err
		}
		batch := make([]key, 0, 32)
		for rows.Next() {
			var k key
			if err := rows.Scan(&k.project, &k.id); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, k)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		for _, k := range batch {
			id, err := reviewqueueprojection.RootID(k.id)
			if err != nil {
				return err
			}
			if id == (reviewqueueprojection.NodeID{}) {
				return historyInconsistent()
			}
			if err := reviewqueueprojection.CheckChildren(projectionNodeReader(ctx, q, k.project), id); err != nil {
				return err
			}
		}
		last = batch[len(batch)-1]
	}
}
