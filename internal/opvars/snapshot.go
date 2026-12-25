package opvars

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/opvarsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// ValidateSnapshot checks every retained operator-variable revision in the
// caller's read transaction: valid keys and values, contiguous revisions from
// one, no repeated consecutive state, a set first revision, known projects and
// the per-scope set-variable bound.
func ValidateSnapshot(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,key,typeof(key)='text',CASE WHEN typeof(revision)='integer' THEN revision END,`+storedValue+`,actor_id,created_at
        FROM operator_variable_history ORDER BY project_id,key,revision`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var project, key string
	var last int64
	var previous sql.NullString
	started := false
	set := map[string]int{}
	finish := func() {
		if started && previous.Valid && opvarsmodel.ValidKey(key) {
			set[project]++
		}
	}
	for rows.Next() {
		if err = ctx.Err(); err != nil {
			return err
		}
		var p, k, actor, at string
		var storedRevision sql.NullInt64
		var value sql.NullString
		var textKey, unset bool
		if err = rows.Scan(&p, &k, &textKey, &storedRevision, &value, &unset, &actor, &at); err != nil {
			return err
		}
		descriptor, typed := settingsmodel.StoredDescriptor(k)
		if !textKey || !storedRevision.Valid || !typed && !opvarsmodel.ValidKey(k) || !value.Valid && !unset {
			return unavailable()
		}
		if typed {
			scope := opvarsmodel.ScopeProject
			if p == "" {
				scope = opvarsmodel.ScopeInstance
			}
			if !descriptor.ValidScope(scope) || value.Valid && !descriptor.ValidValue(value.String) {
				return unavailable()
			}
			if descriptor.WorkerID != "" {
				var exists bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workers WHERE project_id=? AND id=?)`, p, descriptor.WorkerID).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					return unavailable()
				}
			}
		}
		rev := storedRevision.Int64
		if _, err = scanEntry(value, rev, actor, at); err != nil {
			return err
		}
		if !started || p != project || k != key {
			finish()
			if rev != 1 || !value.Valid {
				return unavailable()
			}
			project, key, started = p, k, true
		} else if rev != last+1 || value.Valid == previous.Valid && value.String == previous.String {
			return unavailable()
		}
		last, previous = rev, value
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	finish()
	for _, n := range set {
		if n > opvarsmodel.MaxKeys {
			return unavailable()
		}
	}
	var orphans int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM operator_variable_history h LEFT JOIN projects p ON p.id=h.project_id WHERE h.project_id<>'' AND p.id IS NULL`).Scan(&orphans); err != nil {
		return err
	}
	if orphans != 0 {
		return unavailable()
	}
	return nil
}
