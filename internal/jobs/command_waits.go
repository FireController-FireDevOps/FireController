package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

const (
	commandWaitPage  = 100
	commandWaitCheck = 30 * time.Second
	commandEnded     = "command_ended"
	commandUnknown   = "command_unknown"
	commandTimeLimit = "command_time_limit"
)

// liveCommandWaits selects waits b whose job can still be waiting for them.
const liveCommandWaits = ` FROM job_typed_blockers b JOIN jobs j ON j.project_id=b.project_id AND j.id=b.job_id
	WHERE b.kind='command' AND j.status<>'completed'
	AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=b.project_id)`

// commandHost is the machine a command wait belongs to: the one that can wake
// the job's worker. Without such a chat the worker would sleep for good.
func commandHost(ctx context.Context, tx *sql.Tx, j job) (string, error) {
	var host string
	err := tx.QueryRowContext(ctx, `SELECT lower(host) FROM worker_wake_locations WHERE project_id=? AND worker_id=? AND kind IN ('codex','claude') AND host<>''`, j.ProjectID, j.WorkerID).Scan(&host)
	if errors.Is(err, sql.ErrNoRows) {
		return "", core.Fail("command_wait_unreachable", "Nothing could wake this job's worker when the command ends: it has no Codex or Claude Code chat registered for wake-ups. Keep waiting for the command in the chat, or register the chat with worker_wake_location_claim first.", http.StatusConflict)
	}
	return host, err
}

func commandEndedText(resolution *jobblocker.Resolution) string {
	b := resolution.Blocker
	what := strings.Join(strings.Fields(b.Text), " ")
	switch resolution.Outcome {
	case commandUnknown:
		return fmt.Sprintf("Command %s (%s) can't be waited for this way: the wake helper on %s has no command_status set. Wait for it in the chat instead.", b.CommandID, what, b.Host)
	case commandTimeLimit:
		return fmt.Sprintf("The time limit for command %s on %s passed and nobody reported how it ended (%s). It may still be running: look it up there.", b.CommandID, b.Host, what)
	}
	return fmt.Sprintf("Command %s on %s %s (%s). Look up its output there.", b.CommandID, b.Host, resolution.Evidence, what)
}

// recordCommandEnded tells the worker how a command ended while its job still
// waits for something else.
func recordCommandEnded(ctx context.Context, tx *sql.Tx, scope core.Scope, j job, resolution *jobblocker.Resolution) error {
	if j.WorkerID == "" || resolution.Blocker.Kind != jobblocker.Command || resolution.Outcome == "cancelled" {
		return nil
	}
	body := commandEndedText(resolution) + fmt.Sprintf(" Job %s still waits for something else.", j.ID)
	_, err := inbox.PublishControllerMessage(ctx, tx, scope, "command-ended:"+resolution.Blocker.ID, j.WorkerID, body)
	return err
}

type commandWait struct {
	BlockerID string `json:"blocker_id"`
	CommandID string `json:"command_id"`
}

type commandWaitPageBody struct {
	Items     []commandWait `json:"items"`
	NextAfter string        `json:"next_after,omitempty"`
}

// getCommandWaits lists the commands one machine should look up.
func getCommandWaits(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		query, err := core.QueryKeys(r, "invalid_query", "host", "after")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		host, after := strings.ToLower(query.Get("host")), query.Get("after")
		if !wakeToken(host, 253) || after != "" && !validPrimaryID(after) {
			core.WriteError(w, core.Fail("validation_failed", "Supply a valid host and position.", http.StatusBadRequest))
			return
		}
		page := commandWaitPageBody{Items: []commandWait{}}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT b.id,b.target_command`+liveCommandWaits+` AND b.project_id=? AND b.target_host=? AND b.id>? ORDER BY b.id LIMIT ?`, scope.ProjectID, host, after, commandWaitPage)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var item commandWait
				if err := rows.Scan(&item.BlockerID, &item.CommandID); err != nil {
					return err
				}
				page.Items = append(page.Items, item)
			}
			return rows.Err()
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if len(page.Items) == commandWaitPage {
			page.NextAfter = page.Items[len(page.Items)-1].BlockerID
		}
		core.WriteJSON(w, http.StatusOK, page)
	}
}

type commandEndedRequest struct {
	Host string `json:"host"`
	// ExitStatus is absent when the machine has no way to look commands up.
	ExitStatus *int `json:"exit_status,omitempty"`
}

// reportCommandEnded clears one command wait with what its machine found. A wait
// that is already gone is not an error, so a report can be repeated.
func reportCommandEnded(store *core.Store, config registration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		blocker := r.PathValue("blocker_id")
		var req commandEndedRequest
		if err = core.ReadJSON(w, r, &req); err != nil {
			core.WriteError(w, err)
			return
		}
		if !validPrimaryID(blocker) || !wakeToken(req.Host, 253) || req.ExitStatus != nil && (*req.ExitStatus < 0 || *req.ExitStatus > 255) {
			core.WriteError(w, core.Fail("validation_failed", "Supply the wait, its host and an exit status from 0 to 255.", http.StatusBadRequest))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "jobs.command_ended", Target: blocker, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			value := receipt{ID: blocker, Revision: 1, Outcome: "unchanged"}
			var live bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1`+liveCommandWaits+` AND b.project_id=? AND b.id=? AND b.target_host=?)`, scope.ProjectID, blocker, strings.ToLower(req.Host)).Scan(&live)
			if err != nil || !live {
				return value, err
			}
			outcome, evidence := commandUnknown, "The machine has no way to look commands up."
			if req.ExitStatus != nil {
				outcome, evidence = commandEnded, fmt.Sprintf("ended with exit status %d", *req.ExitStatus)
			}
			value.Outcome = "updated"
			return value, settleJobBlockers(ctx, tx, core.Scope{ProjectID: scope.ProjectID, PrincipalID: scope.PrincipalID}, config, "kind='command' AND id=?", []any{blocker}, outcome, evidence)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, result)
	}
}

// CommandDeadlines ends command waits at their time limit, so a worker is woken
// even when its machine never reports back.
type CommandDeadlines struct {
	store  *core.Store
	config registration
	report func(error)
	now    func() time.Time
}

func NewCommandDeadlines(store *core.Store, projection func(context.Context, *sql.Tx, string, string) error, report func(error)) *CommandDeadlines {
	return &CommandDeadlines{store: store, config: registration{publicProjection: projection}, report: report, now: time.Now}
}

// Run checks until ctx ends, starting at once for limits that passed while the
// service was down.
func (c *CommandDeadlines) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(commandWaitCheck)
		defer ticker.Stop()
		for {
			if err := c.Settle(ctx); err != nil && ctx.Err() == nil {
				c.report(err)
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

// Settle checks deadlines and fresh Codex readings before sending one grouped
// notice per recipient. Each clear still goes through the regular job edit.
func (c *CommandDeadlines) Settle(ctx context.Context) error {
	type wait struct{ project, id, kind, worker string }
	var due []wait
	now := c.now()
	ready := func(ctx context.Context, tx *sql.Tx, w wait) bool {
		if w.kind != "codex_usage" {
			return true
		}
		r := core.WorkerComputer(ctx, tx, w.project, w.worker)
		return r.FreshUsage(now) && !r.Codex.Held
	}
	err := c.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		due = nil
		rows, err := tx.QueryContext(ctx, `SELECT b.project_id,b.id,b.kind,b.target_worker FROM job_typed_blockers b
   JOIN jobs j ON j.project_id=b.project_id AND j.id=b.job_id
   WHERE b.kind IN ('command','date','job_changed','codex_usage') AND (b.kind IN ('command','date') AND b.deadline_unix<=? OR b.kind='codex_usage'
      OR b.kind='job_changed' AND EXISTS(SELECT 1 FROM jobs t WHERE t.project_id=b.project_id AND t.id=b.target_job AND t.revision>b.since_revision))
   AND j.status<>'completed' AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=b.project_id)
   ORDER BY b.deadline_unix,b.project_id,b.id`, now.Unix())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var w wait
			if err := rows.Scan(&w.project, &w.id, &w.kind, &w.worker); err != nil {
				return err
			}
			if ready(ctx, tx, w) {
				due = append(due, w)
			}
			if len(due) == commandWaitPage {
				break
			}
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	var failures []error
	for _, w := range due {
		failures = append(failures, c.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if !ready(ctx, tx, w) {
				return nil
			}
			scope := core.Scope{ProjectID: w.project, PrincipalID: "service-job-blockers"}
			outcome, evidence := commandTimeLimit, "The time limit passed with no report."
			switch w.kind {
			case "job_changed":
				outcome, evidence = "job_changed", "The watched job has a new revision."
			case "date":
				outcome, evidence = "date_reached", "The date arrived."
			case "codex_usage":
				outcome, evidence = "usage_available", "The computer reports Codex usage is available."
			}
			return settleJobBlockers(ctx, tx, scope, c.config, "kind=? AND id=?", []any{w.kind, w.id}, outcome, evidence)
		}))
	}
	return errors.Join(append(failures, c.notifyParked(ctx, now))...)
}
