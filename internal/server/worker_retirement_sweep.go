package server

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type workerRetirementKey struct {
	project, worker string
}

// RunTemporaryWorkerRetirement handles workers with no known chat. The wake
// helper on the claim host handles workers whose Codex turn it can observe.
func RunTemporaryWorkerRetirement(ctx context.Context, store *core.Store, report func(error)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		var after workerRetirementKey
		for ctx.Err() == nil {
			batch, err := readHeadlessWorkers(ctx, store.DB(), after)
			if err != nil && ctx.Err() == nil {
				report(err)
			}
			for _, key := range batch {
				err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
					_, err := tryAutomaticRetirement(ctx, tx, key.project, key.worker, nil, time.Now())
					return err
				})
				if err != nil && ctx.Err() == nil {
					report(err)
				}
				after = key
			}
			if len(batch) < temporaryRetirementBatch {
				after = workerRetirementKey{}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

const temporaryRetirementBatch = 50

func readHeadlessWorkers(ctx context.Context, db *sql.DB, after workerRetirementKey) ([]workerRetirementKey, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, `SELECT p.project_id,p.worker_id FROM worker_lifecycles p
 WHERE (p.project_id,p.worker_id)>(?,?) AND `+eligibleTemporaryWorker+` AND `+noWorkerChat+
		` ORDER BY p.project_id,p.worker_id LIMIT ?`, after.project, after.worker, temporaryRetirementBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []workerRetirementKey
	for rows.Next() {
		var key workerRetirementKey
		if err := rows.Scan(&key.project, &key.worker); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, errors.Join(rows.Err(), rows.Close())
}
