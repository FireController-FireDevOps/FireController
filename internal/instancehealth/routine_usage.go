package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// A login-backed routine gets only its stored prompt. Put the reason in
// its inbox, in the transaction recording the reading. The helper names
// only a routine it serves. Check the current role, claim and pause again.
func routineUsageNotice(ctx context.Context, tx *sql.Tx, project string, now time.Time, report computers.Report, record *computers.Record) (string, error) {
	u := report.Codex
	if report.UsageRoutine == "" || u == nil || record.Codex != u || u.Sampled <= now.Unix()-20*60 {
		return "", nil
	}
	worker, err := inbox.RoleHolder(ctx, tx, project, inbox.RoleCoordinator)
	if err != nil || worker == "" {
		return "", err
	}
	var target string
	err = tx.QueryRowContext(ctx, `SELECT l.target FROM worker_wake_locations l
 LEFT JOIN worker_pause_state p ON p.project_id=l.project_id AND p.worker_id=l.worker_id
 LEFT JOIN worker_retirements r ON r.project_id=l.project_id AND r.worker_id=l.worker_id
 WHERE l.project_id=? AND l.worker_id=? AND l.kind='routine' AND coalesce(p.paused,0)=0 AND r.worker_id IS NULL`, project, worker).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil || report.UsageRoutine != "*" && target != report.UsageRoutine {
		return target, err
	}
	tell := func(kind, body string) error {
		key := fmt.Sprintf("codex-usage:%s:%s:%d", report.Host, kind, u.Sampled)
		_, err := inbox.PublishControllerMessageOnce(ctx, tx, core.Scope{ProjectID: project, PrincipalID: servicePrincipal}, key, worker, body)
		return err
	}
	if u.Held {
		if record.UsageHeldWorker == worker {
			return target, nil
		}
		record.UsageHeldWorker = worker
		reset := ""
		if u.Expected > now.Unix() {
			reset = " Expected reset " + usageTime(u.Expected) + "."
		}
		return target, tell("out", "Codex is out of usage on "+report.Host+"."+reset+" Messages wait in the inbox. You’ll be told when Codex is back.")
	}
	held := record.UsageHeldWorker
	record.UsageHeldWorker = ""
	if held == worker {
		if err := tell("back", "Codex has usage again on "+report.Host+". Waiting chats are waking in stages. Resume work that was waiting for Codex."); err != nil {
			return "", err
		}
	}
	if !u.Reached {
		var weekly computers.UsageWindow
		for _, w := range u.Windows {
			if w.Minutes >= 7*24*60 && w.Minutes > weekly.Minutes {
				weekly = w
			}
		}
		if weekly.Reset > now.Unix() && weekly.Left <= computers.WeeklyWarning && weekly.Reset > record.UsageWarnedFor+60 {
			record.UsageWarnedFor = weekly.Reset
			return target, tell("low", fmt.Sprintf("Codex has %d%% of this week’s usage left on %s. It resets at %s.", weekly.Left, report.Host, usageTime(weekly.Reset)))
		}
	}
	return target, nil
}

func usageTime(unix int64) string {
	return time.Unix(unix, 0).UTC().Format("15:04 UTC on Monday 2 January")
}
