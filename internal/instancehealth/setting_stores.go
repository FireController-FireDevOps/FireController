package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// healthRevisionKey counts changes to the operations home and operators, so
// their settings carry an exact revision guard like every other setting.
const healthRevisionKey = "instance_health_settings_revision"

// SettingStores serves the watched branches and instance health routing
// settings from their own records.
func SettingStores() []opvars.Store {
	return []opvars.Store{
		{Name: settingsmodel.StoreBranches, Read: readBranchesSetting, Write: writeBranchesSetting},
		{Name: settingsmodel.StoreHealth, Read: readHealthSetting, Write: writeHealthSetting},
	}
}

func splitList(value string) []string {
	out := []string{}
	for part := range strings.SplitSeq(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func readBranchesSetting(ctx context.Context, tx *sql.Tx, project, _ string) (string, bool, int64, error) {
	current, err := core.ReadWatchedBranches(ctx, tx, project)
	return strings.Join(current.Branches, ","), len(current.Branches) > 0, current.Revision, err
}

func writeBranchesSetting(ctx context.Context, tx *sql.Tx, scope core.Scope, _ string, value *string, expected int64) (int64, error) {
	branches := []string{}
	if value != nil {
		branches = splitList(*value)
	}
	current, err := core.ReplaceWatchedBranches(ctx, tx, scope.ProjectID, scope.PrincipalID, expected, branches, time.Now())
	if err != nil {
		return 0, err
	}
	return current.Revision, inbox.WithdrawUnwatchedBranchRed(ctx, tx, scope.ProjectID)
}

func healthRevision(ctx context.Context, tx *sql.Tx) (int64, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, healthRevisionKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	revision, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || revision < 1 {
		return 0, core.Fail("storage_unavailable", "The stored instance health settings revision is unavailable.", 500)
	}
	return revision, nil
}

func readHealthSetting(ctx context.Context, tx *sql.Tx, _, key string) (string, bool, int64, error) {
	revision, err := healthRevision(ctx, tx)
	if err != nil {
		return "", false, 0, err
	}
	s, err := loadSettings(ctx, tx, nil)
	if err != nil {
		return "", false, 0, err
	}
	if key == settingsmodel.OperationsHome {
		return s.OperationsHomeProjectID, s.OperationsHomeProjectID != "", revision, nil
	}
	workers := make([]string, 0, len(s.Operators))
	for _, o := range s.Operators {
		workers = append(workers, o.WorkerID)
	}
	return strings.Join(workers, ","), len(workers) > 0, revision, nil
}

func operatorIDs(operators []Operator) []string {
	ids := make([]string, 0, len(operators))
	for _, o := range operators {
		ids = append(ids, o.WorkerID)
	}
	return ids
}

// writeHealthSetting records who changed the routing, and from what, as an event.
func writeHealthSetting(ctx context.Context, tx *sql.Tx, scope core.Scope, key string, value *string, expected int64) (int64, error) {
	s, err := loadSettings(ctx, tx, nil)
	if err != nil {
		return 0, err
	}
	home := s.OperationsHomeProjectID
	if key == settingsmodel.OperationsHome {
		if err = writeOperationsHome(ctx, tx, scope, value); err != nil {
			return 0, err
		}
	} else if err = writeOperators(ctx, tx, home, value); err != nil {
		return 0, err
	}
	next := expected + 1
	after, err := loadSettings(ctx, tx, nil)
	if err != nil {
		return 0, err
	}
	type routing struct {
		Home      string   `json:"operations_home_project_id"`
		Operators []string `json:"operators"`
	}
	if err = core.AppendEvent(ctx, tx, scope, "instance.health.routing_changed", key, next, struct {
		Before routing `json:"before"`
		After  routing `json:"after"`
	}{routing{home, operatorIDs(s.Operators)}, routing{after.OperationsHomeProjectID, operatorIDs(after.Operators)}}); err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, healthRevisionKey, strconv.FormatInt(next, 10)); err != nil {
		return 0, err
	}
	return next, nil
}

// writeOperationsHome moves health issues to another project. Operators are
// workers of the old home, so they are cleared.
func writeOperationsHome(ctx context.Context, tx *sql.Tx, scope core.Scope, value *string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM instance_operators`); err != nil {
		return err
	}
	if value == nil {
		_, err := tx.ExecContext(ctx, `DELETE FROM instance_health_settings`)
		return err
	}
	home := *value
	if !entityIDPattern.MatchString(home) || !strings.HasPrefix(home, "project_") {
		return core.Fail("validation_failed", "Use a project_ identity for the operations home.", 400)
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE id=?)`, home).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return core.Fail("not_found", "The operations home project is unavailable.", 404)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO instance_health_settings(id,operations_home_project_id,actor_id,updated_at) VALUES(1,?,?,?)
 ON CONFLICT(id) DO UPDATE SET operations_home_project_id=excluded.operations_home_project_id,actor_id=excluded.actor_id,updated_at=excluded.updated_at`, home, scope.PrincipalID, stamp(time.Now()))
	return err
}

func writeOperators(ctx context.Context, tx *sql.Tx, home string, value *string) error {
	workers := []string{}
	if value != nil {
		workers = splitList(*value)
	}
	if home == "" && len(workers) > 0 {
		return core.Fail("validation_failed", "Set settings.health.operations_home before naming operators.", 409)
	}
	seen := map[string]bool{}
	valid := len(workers) <= maxOperators
	for _, worker := range workers {
		valid = valid && entityIDPattern.MatchString(worker) && strings.HasPrefix(worker, "worker_") && !seen[worker]
		seen[worker] = true
	}
	if !valid {
		return core.Fail("validation_failed", "Use at most 16 distinct worker_ identities from the operations home project.", 400)
	}
	for _, worker := range workers {
		if err := core.CheckActiveWorker(ctx, tx, home, worker); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM instance_operators`); err != nil {
		return err
	}
	for _, worker := range workers {
		if _, err := tx.ExecContext(ctx, `INSERT INTO instance_operators(project_id,worker_id) VALUES(?,?)`, home, worker); err != nil {
			return err
		}
	}
	return nil
}
