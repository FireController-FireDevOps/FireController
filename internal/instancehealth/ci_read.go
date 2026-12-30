package instancehealth

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const (
	ciReadKind   = "ci_read_failed"
	ciPassedKind = "ci_read_passed"
	// ciPassedLate is how long after a pass the user is still told about it
	// when its PR merged before any check saw it.
	ciPassedLate = 24 * time.Hour
)

// ciReadSteps tells a project's coordinator how to get one PR merged while
// FireController cannot read its CI.
const ciReadSteps = "You don't have to wait for a FireController fix. What to do for a PR that must merge now: open its checks on GitHub (gh pr checks NUMBER); if every required check passed on its newest commit, pass that commit with review_ci_pass (pull_number, head_sha, and a reason saying what you checked), or on the command line: fc reviews ci-pass. It never skips reviews, never passes a failed check and ends with the next push. The user is told each time. Other PRs can wait."

// ciPasses tells the user each time a coordinator let a PR through because
// its CI could not be read (agreed on 24 Dec 2026), so it is critical,
// which reaches the phone. It clears when the PR closes, gets a new commit or
// its CI is read as failed.
func ciPasses(ctx context.Context, tx *sql.Tx, now time.Time) (finding, error) {
	f := finding{kind: ciPassedKind, ok: true}
	rows, err := tx.QueryContext(ctx, `SELECT p.name,x.project_id,x.pull_number,x.head_sha,x.reason,x.passed_at,coalesce(w.name,x.worker_id),
 EXISTS(SELECT 1 FROM review_current_pulls c
  JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
  JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
  WHERE c.project_id=x.project_id AND c.number=x.pull_number AND v.state='open' AND v.head_sha=x.head_sha),
 EXISTS(SELECT 1 FROM instance_health_issues i WHERE i.kind=?1 AND i.subject=x.project_id||'/'||x.pull_number||'@'||substr(x.head_sha,1,12))
 FROM review_merge_ci_passes x JOIN projects p ON p.id=x.project_id LEFT JOIN workers w ON w.project_id=x.project_id AND w.id=x.worker_id
 ORDER BY x.passed_at DESC LIMIT 200`, ciPassedKind)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	for rows.Next() {
		var project, id, head, reason, at, worker string
		var number int64
		var current, told bool
		if err := rows.Scan(&project, &id, &number, &head, &reason, &at, &worker, &current, &told); err != nil {
			return f, err
		}
		if !current && (told || now.Sub(parse(at)) > ciPassedLate) {
			continue
		}
		f.problems = append(f.problems, observation{kind: ciPassedKind, subject: fmt.Sprintf("%s/%d@%s", id, number, head[:12]), severity: "critical", detail: fmt.Sprintf(
			"%s, coordinator of %s, passed the CI of #%d at %s UTC because FireController could not read it. Reviews still count, and it ends with a new commit. Reason: %s",
			short(worker, 60), short(project, 60), number, parse(at).UTC().Format("15:04"), short(reason, 150))})
	}
	return f, rows.Err()
}

// ciReadFailures reports each cause that keeps FireController from reading
// required CI, once however many PRs it hits. The reader is FireController's
// own, so operations hears it (alerts rule 2). It clears by itself once no PR
// is still failing for that cause.
func ciReadFailures(now time.Time, read func(time.Time) ([]reviewprovider.CIReadFault, bool)) finding {
	faults, settled := read(now)
	f := finding{kind: ciReadKind, ok: true}
	if !settled {
		// Just after a restart nothing has been read yet. Keep open issues
		// until a still-broken reader has had time to fail again.
		f.resolveOnly = map[string]bool{}
	}
	for _, fault := range faults {
		pulls := "1 PR"
		if fault.Pulls != 1 {
			pulls = fmt.Sprintf("%d PRs", fault.Pulls)
		}
		f.problems = append(f.problems, observation{kind: ciReadKind, subject: fault.Cause, severity: "warning", escalate: time.Hour, coordinatorRepositories: fault.Repositories, coordinatorSteps: ciReadSteps, detail: fmt.Sprintf(
			"FireController has not been able to read required CI for %s in %s since %s UTC (%s, %d reads in a row each). Their CI shows as unverified and the merge gate approves none of them until a read works.",
			pulls, strings.Join(fault.Repositories, ", "), fault.Since.UTC().Format("15:04"), fault.Cause, reviewprovider.CIReadFaultStreak)})
	}
	return f
}
