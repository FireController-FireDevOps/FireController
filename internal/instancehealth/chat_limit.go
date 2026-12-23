package instancehealth

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const (
	chatLimitKind = "coderabbit_chat_limit"
	// A chat limit lasts at most an hour. One that began and ended between two
	// checks, or while the service was down, is still reported this long after.
	chatLimitLate = time.Hour
)

// chatLimits reports each time a CodeRabbit account met its chat limit. The
// reviews wait and retry by themselves, but the user asked to be told every
// time (23 Dec 2026), so it is critical, which reaches the phone, and clears
// once the limit has passed. It reads the recorded replies, so a restart
// neither loses nor repeats an alert. Only this monitor writes the kind.
func chatLimits(ctx context.Context, tx *sql.Tx, now time.Time) (finding, error) {
	f := finding{kind: chatLimitKind, ok: true}
	// Overlapping replies are one limit, met by two projects at once. Look back
	// past the late window so its first reply, which names it, stays in view.
	rows, err := tx.QueryContext(ctx, `SELECT a.provider,a.account,p.name,o.pull_number,h.met,h.until FROM (
		SELECT attempt_id,json_extract(body_json,'$.input.observation.ResponseCreatedAt') AS met,json_extract(body_json,'$.input.observation.RetryNotBefore') AS until
		FROM review_hosted_preflight INDEXED BY review_hosted_preflight_chat_cooldown WHERE `+core.ReviewHostedPreflightReasonSQL+`='`+reviewprovider.HostedChatCooldownReason+`') h
		CROSS JOIN review_execution_attempts a ON a.id=h.attempt_id
		JOIN review_operations o ON o.id=a.operation_id JOIN projects p ON p.id=o.project_id
		WHERE julianday(h.met)<=julianday(h.until) AND julianday(h.until)>julianday(?)
		ORDER BY a.provider,a.account,julianday(h.met),a.id LIMIT 200`, stamp(now.Add(-2*chatLimitLate)))
	if err != nil {
		return f, err
	}
	defer rows.Close()
	type limit struct {
		provider, account, project string
		pull                       int64
		met, until                 time.Time
	}
	var limits []limit
	for rows.Next() {
		var l limit
		var met, until string
		if err := rows.Scan(&l.provider, &l.account, &l.project, &l.pull, &met, &until); err != nil {
			return f, err
		}
		l.met, l.until = parse(met), parse(until)
		if last := len(limits) - 1; last >= 0 && limits[last].provider == l.provider && limits[last].account == l.account && l.met.Before(limits[last].until) {
			if l.until.After(limits[last].until) {
				limits[last].until = l.until
			}
			continue
		}
		limits = append(limits, l)
	}
	if err := rows.Err(); err != nil {
		return f, err
	}
	for _, l := range limits {
		subject := short(l.account+" "+l.met.UTC().Format(time.RFC3339), 160)
		if !now.Before(l.until) {
			// Already over: tell once if no check saw it, then let it clear.
			var told bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_health_issues WHERE kind=? AND subject=?)`, chatLimitKind, subject).Scan(&told); err != nil {
				return f, err
			}
			if told || now.Sub(l.until) > chatLimitLate {
				continue
			}
		}
		f.problems = append(f.problems, observation{kind: chatLimitKind, subject: subject, severity: "critical", detail: fmt.Sprintf(
			"CodeRabbit's chat limit stopped the Hosted review of %s #%d at %s UTC. This counts comments, not reviews. Every Hosted review on the CodeRabbit account %s waits until %s UTC (%d minutes), then starts again by itself.",
			short(l.project, 80), l.pull, l.met.UTC().Format("15:04"), short(l.account, 80), l.until.UTC().Format("15:04"), int(math.Ceil(l.until.Sub(l.met).Minutes())))})
	}
	return f, nil
}
