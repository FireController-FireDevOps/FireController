package core

import (
	"context"
	"database/sql"
)

const workerLifecycleTable = `CREATE TABLE IF NOT EXISTS worker_lifecycles (
 project_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 worker_type TEXT NOT NULL CHECK(worker_type IN ('temporary','permanent')),
 idle_since INTEGER NOT NULL CHECK(idle_since>=0),
 started_by TEXT NOT NULL,
 had_chat INTEGER NOT NULL CHECK(had_chat IN (0,1)),
 PRIMARY KEY(project_id,worker_id),
 FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id) ON DELETE CASCADE
)`

const workerLifecycleJobUpdate = `CREATE TRIGGER IF NOT EXISTS worker_lifecycle_job_update
 AFTER UPDATE OF worker_id,status ON jobs
 WHEN old.worker_id IS NOT NULL AND old.status<>'completed'
 AND (new.worker_id IS NOT old.worker_id OR new.status='completed')
 BEGIN
  UPDATE worker_lifecycles SET idle_since=unixepoch() WHERE project_id=old.project_id AND worker_id=old.worker_id;
 END`

const workerLifecycleJobDelete = `CREATE TRIGGER IF NOT EXISTS worker_lifecycle_job_delete
 AFTER DELETE ON jobs WHEN old.worker_id IS NOT NULL AND old.status<>'completed'
 BEGIN
  UPDATE worker_lifecycles SET idle_since=unixepoch() WHERE project_id=old.project_id AND worker_id=old.worker_id;
 END`

const workerLifecycleWakeClaim = `CREATE TRIGGER IF NOT EXISTS worker_lifecycle_wake_claim
 AFTER INSERT ON worker_wake_locations
 BEGIN
  UPDATE worker_lifecycles SET had_chat=1 WHERE project_id=new.project_id AND worker_id=new.worker_id;
 END`

var workerLifecycleSchema = [...]string{
	workerLifecycleTable, workerLifecycleJobUpdate, workerLifecycleJobDelete, workerLifecycleWakeClaim,
}

// SetWorkerType resets the idle clock when the type changes. An editor
// setting a legacy worker's type does not become its launcher.
func SetWorkerType(ctx context.Context, tx *sql.Tx, scope Scope, worker, workerType string) error {
	return writeWorkerType(ctx, tx, scope.ProjectID, worker, workerType, "")
}

func writeWorkerType(ctx context.Context, tx *sql.Tx, project, worker, workerType, starter string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO worker_lifecycles(project_id,worker_id,worker_type,idle_since,started_by,had_chat)
 VALUES(?,?,?,unixepoch(),?,EXISTS(SELECT 1 FROM worker_wake_locations WHERE project_id=? AND worker_id=?)
 OR EXISTS(SELECT 1 FROM events WHERE project_id=? AND resource_id=? AND event_type='worker.wake_location_changed'))
 ON CONFLICT(project_id,worker_id) DO UPDATE SET worker_type=excluded.worker_type,idle_since=excluded.idle_since
 WHERE worker_lifecycles.worker_type<>excluded.worker_type`, project, worker, workerType, starter, project, worker, project, worker)
	return err
}

func ResetWorkerIdleClock(ctx context.Context, tx *sql.Tx, project, worker string) error {
	_, err := tx.ExecContext(ctx, `UPDATE worker_lifecycles SET idle_since=unixepoch() WHERE project_id=? AND worker_id=?`, project, worker)
	return err
}
