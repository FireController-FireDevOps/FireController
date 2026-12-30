package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// writePullScheduling saves one PR's pause choice over whatever is there.
func writePullScheduling(ctx context.Context, tx *sql.Tx, scope core.Scope, pull, revision int64, paused bool, reason string) (Receipt, error) {
	if !paused {
		reason = ""
	}
	number := strconv.FormatInt(pull, 10)
	if _, err := tx.ExecContext(ctx, `INSERT INTO review_pull_scheduling(project_id,pull_number,revision,paused,reason,actor_id,updated_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT(project_id,pull_number) DO UPDATE SET revision=excluded.revision,paused=excluded.paused,reason=excluded.reason,actor_id=excluded.actor_id,updated_at=excluded.updated_at`, scope.ProjectID, pull, revision, paused, reason, scope.PrincipalID, stamp()); err != nil {
		return Receipt{}, err
	}
	return Receipt{ID: number, State: "pull_scheduling_updated", Revision: revision}, core.AppendEvent(ctx, tx, scope, "review.pull_scheduling_updated", number, revision, map[string]any{"pull_number": pull, "paused": paused})
}

// keepLostPause records a damaged pause that an ordinary save replaces, and
// returns the revision that the save must expect.
func keepLostPause(ctx context.Context, tx *sql.Tx, scope core.Scope, pull int64, paused bool) (int64, error) {
	hold, err := pauseHold(ctx, tx, scope.ProjectID, pull)
	if err != nil {
		return 0, err
	}
	if hold == nil {
		return 0, schedulingUnavailable()
	}
	action := fixResume
	if paused {
		action = fixKeepPaused
	}
	return hold.Revision, insertRecordFix(ctx, tx, recordFix{hold: *hold, action: action, worker: scope.WorkerID, actor: scope.PrincipalID}, stamp())
}

// saveSettingsAgain replaces a project's damaged review settings with the last
// ones that can be read. It says what a person should check afterwards.
func (e *Engine) saveSettingsAgain(ctx context.Context, tx *sql.Tx, scope core.Scope, hold RecordHold) (check []string, err error) {
	if hold.lost.configuration {
		note, err := e.restoreConfiguration(ctx, tx, scope)
		if err != nil {
			return nil, err
		}
		check = append(check, note)
	}
	if hold.lost.schedule {
		note, err := e.restoreScheduling(ctx, tx, scope, hold.Revision)
		if err != nil {
			return nil, err
		}
		check = append(check, note)
	}
	if hold.lost.policy {
		note, err := restorePolicy(ctx, tx, scope)
		if err != nil {
			return nil, err
		}
		check = append(check, note)
	}
	return check, nil
}

func (e *Engine) restoreConfiguration(ctx context.Context, tx *sql.Tx, scope core.Scope) (string, error) {
	c, latest, found, err := e.lastReadableConfiguration(ctx, tx, scope.ProjectID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", core.Fail("review_settings_lost", "No earlier review settings of this project can be read. Set reviews up again with review_execution_configure.", 409)
	}
	if latest == math.MaxInt64 {
		return "", conflict()
	}
	// A PR that joined the queue since then and has work must stay on it.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT pull_number FROM review_operations WHERE project_id=? AND state IN `+roundPendingStates+` AND typeof(pull_number)='integer' ORDER BY pull_number`, scope.ProjectID)
	if err != nil {
		return "", err
	}
	previous := c
	c.Queue = slices.Clone(c.Queue)
	for rows.Next() {
		var pull int64
		if err := rows.Scan(&pull); err != nil {
			rows.Close()
			return "", err
		}
		if !slices.Contains(c.Queue, pull) {
			c.Queue = append(c.Queue, pull)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	c.ExpectedRevision = &latest
	if err := e.validateConfiguration(c); err != nil {
		return "", err
	}
	if _, err := e.persistConfiguration(ctx, tx, scope, previous, c, latest, 0, nil); err != nil {
		return "", err
	}
	return "Review settings are back to the last version that could be read. Check the review queue: a PR added or removed since then may need it again.", nil
}

func (e *Engine) restoreScheduling(ctx context.Context, tx *sql.Tx, scope core.Scope, known int64) (string, error) {
	if known >= math.MaxInt64-1 {
		return "", conflict()
	}
	hosted, cli, found, err := lastSchedulingChoice(ctx, tx, scope.ProjectID)
	if err != nil {
		return "", err
	}
	next := schedulingRecord{Scheduling: Scheduling{ProjectID: scope.ProjectID, Revision: known + 1, AutomaticHosted: hosted, AutomaticCLI: cli, AuthorizingWorkerID: scope.WorkerID}, actor: scope.PrincipalID}
	note := "Automatic reviews are set as they were."
	if hosted || cli {
		allowed := false
		if scope.WorkerID != "" {
			if next.credential, err = e.store.AuthenticatedCredentialID(ctx, tx, scope); err != nil {
				return "", err
			}
			if allowed, err = schedulingAuthorizerAllowed(ctx, tx, next); err != nil {
				return "", err
			}
		}
		if !allowed {
			// The original authorizer stays when its own fields survived.
			var actor, worker, credential any
			if err := tx.QueryRowContext(ctx, `SELECT actor_id,worker_id,credential_id FROM review_scheduling WHERE project_id=?`, scope.ProjectID).Scan(&actor, &worker, &credential); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", err
			}
			original := next
			var ok [3]bool
			original.actor, ok[0] = actor.(string)
			original.AuthorizingWorkerID, ok[1] = worker.(string)
			original.credential, ok[2] = credential.(string)
			if ok[0] && ok[1] && ok[2] && identifier.MatchString(original.actor) {
				if allowed, err = schedulingAuthorizerAllowed(ctx, tx, original); err != nil {
					return "", err
				}
				if allowed {
					next = original
				}
			}
		}
		if !allowed {
			next.AutomaticHosted, next.AutomaticCLI, next.credential = false, false, ""
			note = "Automatic reviews are off now, because nobody who may allow them could be found. An agent of this project can turn them on again."
		}
	} else if !found {
		note = "Automatic reviews are off now, because the earlier choice could not be read. Turn them on again if this project uses them."
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO review_scheduling(project_id,revision,automatic_hosted,automatic_cli,actor_id,worker_id,credential_id,updated_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(project_id) DO UPDATE SET revision=excluded.revision,automatic_hosted=excluded.automatic_hosted,automatic_cli=excluded.automatic_cli,actor_id=excluded.actor_id,worker_id=excluded.worker_id,credential_id=excluded.credential_id,updated_at=excluded.updated_at`,
		scope.ProjectID, next.Revision, next.AutomaticHosted, next.AutomaticCLI, next.actor, next.AuthorizingWorkerID, next.credential, stamp()); err != nil {
		return "", err
	}
	event := scope
	event.PrincipalID = next.actor // The settings row names the same actor.
	return note, core.AppendEvent(ctx, tx, event, "review.scheduling_updated", scope.ProjectID, next.Revision, map[string]any{"automatic_hosted": next.AutomaticHosted, "automatic_cli": next.AutomaticCLI, "hosted_basis_revision": next.Revision, "cli_basis_revision": next.Revision})
}

// lastSchedulingChoice reads the two switches from the row, or else from the
// newest saved change that still shows them.
func lastSchedulingChoice(ctx context.Context, tx *sql.Tx, project string) (hosted, cli, found bool, err error) {
	var rawHosted, rawCLI any
	err = tx.QueryRowContext(ctx, `SELECT automatic_hosted,automatic_cli FROM review_scheduling WHERE project_id=?`, project).Scan(&rawHosted, &rawCLI)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, false, err
	}
	h, hostedOK := rawHosted.(int64)
	c, cliOK := rawCLI.(int64)
	if hostedOK && cliOK && h >= 0 && h <= 1 && c >= 0 && c <= 1 {
		return h == 1, c == 1, true, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT CAST(payload_json AS TEXT) FROM events WHERE project_id=?1 AND event_type='review.scheduling_updated' AND resource_id=?1 ORDER BY revision DESC LIMIT 20`, project)
	if err != nil {
		return false, false, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return false, false, false, err
		}
		var event struct {
			Hosted *bool `json:"automatic_hosted"`
			CLI    bool  `json:"automatic_cli"`
		}
		if !found && json.Unmarshal([]byte(payload), &event) == nil && event.Hosted != nil {
			hosted, cli, found = *event.Hosted, event.CLI, true
		}
	}
	return hosted, cli, found, rows.Err()
}

func restorePolicy(ctx context.Context, tx *sql.Tx, scope core.Scope) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT revision,CAST(body_json AS TEXT),typeof(body_json)='text' FROM review_policy_config WHERE project_id=? ORDER BY revision DESC LIMIT 50`, scope.ProjectID)
	if err != nil {
		return "", err
	}
	var latest int64
	var policy *Policy
	for rows.Next() {
		var revision int64
		var body string
		var text bool
		if err := rows.Scan(&revision, &body, &text); err != nil {
			rows.Close()
			return "", err
		}
		latest = max(latest, revision)
		var p Policy
		if policy == nil && text && len(body) <= 1024 && strictjson.Decode([]byte(body), &p) == nil {
			policy = &p
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	if policy == nil {
		return "", core.Fail("review_settings_lost", "No earlier review rules of this project can be read. Set the required review channels again in the project's settings.", 409)
	}
	if _, err := configurePolicyTx(ctx, tx, scope, PolicyConfiguration{ExpectedRevision: &latest}, *policy); err != nil {
		return "", err
	}
	return "The rules for required reviews are back to the last version that could be read. Check the number of reviews for new PRs.", nil
}
