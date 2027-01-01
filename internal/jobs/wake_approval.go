package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const WakeApprovalDomain = "worker_host_wake_approval"
const WakeApprovalSchemaVersion = 1
const wakeApprovalTable = "worker_host_wake_approvals"
const wakeApprovalDDL = `CREATE TABLE worker_host_wake_approvals (
 project_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 host TEXT NOT NULL CHECK(host=lower(host)),
 target TEXT NOT NULL,
 generation INTEGER NOT NULL CHECK(generation>=1),
 PRIMARY KEY(project_id,worker_id),
 UNIQUE(host,target),
 FOREIGN KEY(project_id,worker_id) REFERENCES worker_host_wake_claims(project_id,worker_id) ON DELETE CASCADE
)`

var wakeApprovalObjects = []core.SchemaObject{{Type: "table", Name: wakeApprovalTable, Table: wakeApprovalTable, SQL: wakeApprovalDDL}}

type wakeApprovalRequest struct {
	ExpectedClaimGeneration int64  `json:"expected_claim_generation"`
	ExpectedRevision        int64  `json:"expected_revision"`
	Host                    string `json:"host"`
	Target                  string `json:"target"`
}

// validateWakeApprovalAuxiliaryObjects permits the constraints in the exact
// table DDL and ordinary non-unique lookup indexes on its columns, but no
// undeclared triggers or indexes that add requirements to writes.
func validateWakeApprovalAuxiliaryObjects(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	var incompatible, trigger bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM pragma_index_list(?, 'main') AS idx
 WHERE idx.origin NOT IN ('pk', 'u') AND (
  idx.origin <> 'c' OR idx."unique" <> 0 OR idx.partial <> 0 OR EXISTS(
   SELECT 1 FROM pragma_index_xinfo(idx.name, 'main') AS cols
   WHERE cols.key = 1 AND (cols.cid < 0 OR COALESCE(cols.coll, '') COLLATE NOCASE NOT IN ('BINARY', 'NOCASE', 'RTRIM'))
  )
 )), EXISTS(
 SELECT 1 FROM main.sqlite_schema
 WHERE type='trigger' AND tbl_name=? COLLATE NOCASE
 )`, wakeApprovalTable, wakeApprovalTable).Scan(&incompatible, &trigger); err != nil {
		return err
	}
	if trigger {
		return core.Fail("schema_invalid", "The wake approval table has an undeclared trigger.", 500)
	}
	if incompatible {
		return core.Fail("schema_invalid", "The wake approval table has an incompatible index.", 500)
	}
	return nil
}

// ValidateWakeApprovalLayout checks the stamped table and its write constraints
// for inactive backup inspection. No predecessor claims are implicitly approved.
func ValidateWakeApprovalLayout(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, required bool) error {
	if required {
		if err := core.ValidateSchemaObjects(ctx, q, WakeApprovalDomain, wakeApprovalObjects, matchJobsDDL); err != nil {
			return err
		}
		return validateWakeApprovalAuxiliaryObjects(ctx, q)
	}
	var count int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name=? COLLATE NOCASE`, wakeApprovalTable).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return core.Fail("schema_invalid", "An unstamped wake approval table is not supported.", 500)
	}
	return nil
}

func requireWakeApprovalOperator(ctx context.Context, tx *sql.Tx, scope core.Scope) error {
	admin, err := core.IsInstanceAdministrator(ctx, tx, scope)
	if err != nil {
		return err
	}
	if !admin {
		return core.Fail("forbidden", "An instance administrator must confirm the wake destination.", 403)
	}
	return nil
}

func approveWakeLocation(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		worker, ok := wakeLocationWorker(w, r)
		if !ok {
			return
		}
		var request wakeApprovalRequest
		if err = core.ReadJSON(w, r, &request); err != nil {
			core.WriteError(w, err)
			return
		}
		request.Host = canonicalWakeHost(request.Host)
		if request.ExpectedRevision < 1 || request.ExpectedClaimGeneration < 1 || !validWakeClaim(wakeLocationClaim{Kind: "codex", Host: request.Host, Target: request.Target}) {
			core.WriteError(w, core.Fail("validation_failed", "Confirm the current revision, claim generation and exact Codex host and destination.", 400))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if err = store.ReadForWrite(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error { return requireWakeApprovalOperator(ctx, tx, scope) }); err != nil {
			core.WriteError(w, err)
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "workers.wake_location.approve", Target: worker, Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if err := requireWakeApprovalOperator(ctx, tx, scope); err != nil {
				return nil, err
			}
			if err := activePrimaryWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return nil, err
			}
			loc, err := readWakeLocation(ctx, tx, scope.ProjectID, worker)
			if err != nil {
				return nil, err
			}
			if loc.Revision != request.ExpectedRevision || loc.Kind != "codex" || loc.ActorWorkerID != worker || loc.Host != request.Host || loc.Target != request.Target || loc.ClaimGeneration != request.ExpectedClaimGeneration {
				return nil, core.Fail("wake_location_changed", "The wake claim changed; confirm the currently enrolled destination.", 409)
			}
			value := receipt{ID: worker, Revision: loc.Revision, Outcome: "unchanged"}
			if loc.HostWake {
				return value, nil
			}
			// Approval is instance-admin only. Release only a permanently
			// retired holder of this exact destination, in the same write as
			// its replacement. Active claims and retirement history stay intact.
			if _, err := tx.ExecContext(ctx, `DELETE FROM worker_host_wake_approvals AS a
 WHERE a.host=? AND a.target=? AND EXISTS (
  SELECT 1 FROM worker_retirements r WHERE r.project_id=a.project_id AND r.worker_id=a.worker_id
 )`, loc.Host, loc.Target); err != nil {
				return nil, err
			}
			var inUse bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_host_wake_approvals WHERE host=? AND target=? AND (project_id<>? OR worker_id<>?))`, loc.Host, loc.Target, scope.ProjectID, worker).Scan(&inUse); err != nil {
				return nil, err
			}
			if inUse {
				return nil, core.Fail("wake_destination_unavailable", "This destination already has an approved wake binding.", 409)
			}
			seq, err := core.AppendEventSequence(ctx, tx, scope, "worker.host_wake_approved", worker, loc.Revision, struct{}{})
			if err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE worker_host_wake_claims SET generation=? WHERE project_id=? AND worker_id=?`, seq, scope.ProjectID, worker); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO worker_host_wake_approvals(project_id,worker_id,host,target,generation)
 VALUES(?,?,?,?,?) ON CONFLICT(project_id,worker_id) DO UPDATE SET host=excluded.host,target=excluded.target,generation=excluded.generation`, scope.ProjectID, worker, loc.Host, loc.Target, seq); err != nil {
				return nil, err
			}
			value.Outcome = "updated"
			return value, nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, json.RawMessage(result))
	}
}
