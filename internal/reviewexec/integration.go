package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/gitref"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Integration: a project may name an integration branch (for example
// develop) that must contain every queued PR's head. While auto-restack is
// on, each pass merges a head the branch lacks into it and pushes with a
// lease on the tip it read. It never rebases, never merges a PR and never
// resolves a conflict: a conflict reaches the PR's review owner through the
// PR's review-blocked condition. See docs/review-source.md#integration-branch.

// IntegrationTarget is one open, queued PR whose head may be missing from
// the project's integration branch.
type IntegrationTarget struct {
	ProjectID    string
	RepositoryID int64
	PullNumber   int64
	Head         string
	Branch       string
	// UnchangedTip skips the attempt when the branch tip still equals it: a
	// conflict against an unchanged tip would only conflict again.
	UnchangedTip string
	// ReportWorkflow, when set, is started on Branch for this PR once the
	// head is checked (settings.review.integration_report_workflow), so a
	// required ancestry report never waits for the branch to move. It is set
	// only on the first look at a head.
	ReportWorkflow string
	BeforePush     func(context.Context) bool
}

// IntegrationOutcome reports one attempt. Outcome is contained (nothing to
// do), pushed, conflict, unchanged (tip still the conflicting one), busy,
// disabled, skipped (the PR is not eligible), parent_pending (a stacked PR
// whose parent the branch has not taken yet), ci_pending or ci_failed (the
// head's own CI is not green yet, see IntegrationHeadCI).
type IntegrationOutcome struct {
	Outcome   string
	Tip       string
	NewTip    string
	Conflicts []string
	// ReportError says why ReportWorkflow could not be started.
	ReportError string
	// Contained: the push only recorded the head as a parent, because its
	// content was already landed under IntegrationContainedTrailer.
	Contained bool
}

// IntegrationContainedTrailer marks a commit on the integration branch that
// already carries a PR head's content, landed by hand (for example as a
// reconciled slice): a line "Contains-PR-Head: <full head SHA>" in its
// message. When merging that head would conflict, integration records the
// head as a parent with a merge that keeps the branch's files unchanged, so
// the branch contains the head and the PR stops conflicting.
const IntegrationContainedTrailer = "Contains-PR-Head"

// Integrator attempts one integration with a capability's GitHub credential.
type Integrator func(context.Context, IntegrationTarget) (IntegrationOutcome, error)

// SetIntegrator installs the integrator for one capability.
func (e *Engine) SetIntegrator(capabilityID string, i Integrator) {
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	if e.integrators == nil {
		e.integrators = map[string]Integrator{}
	}
	e.integrators[capabilityID] = i
}

type integrationRecord struct {
	branch       string
	reported     bool
	outcome      IntegrationOutcome
	projectName  string
	at           time.Time
	failingSince time.Time
}

// integrations remembers the latest attempt per PR head, like restacks.
var integrations = struct {
	last map[string]integrationRecord
	next map[string]int64 // first unvisited position per project
}{last: map[string]integrationRecord{}, next: map[string]int64{}}

const (
	integrationRetryAfter = 15 * time.Minute
	integrationFailingFor = time.Hour
	// A head whose CI is still running, or whose stacked parent is not in
	// yet, is looked at again soon, so the branch takes it shortly after.
	integrationCIPendingRetry = 2 * time.Minute
)

// IntegrationHeadCI is the head's own GitHub Actions verdict: green when the
// latest run of every workflow and event on the exact head completed with
// success, skipped or neutral; failed when any of those failed or was
// cancelled; pending otherwise, including no runs yet. A head is merged into
// the integration branch only when green, so a head that fails its own tests
// never turns that branch red. Commit statuses are not read: an ancestry
// status such as "Develop contains head" waits on this very merge.
func IntegrationHeadCI(runs []reviewprovider.ActionsHeadRun) string {
	latest := latestHeadRuns(runs)
	if len(latest) == 0 {
		return "pending"
	}
	verdict := "green"
	for _, run := range latest {
		switch {
		case headRunUnfinished(run):
			verdict = "pending"
		case !headRunPassed(run):
			return "failed"
		}
	}
	return verdict
}

func integrationKey(project string, pull int64, head string) string {
	return restackKey(project, pull, head)
}

// integrationBranch is the project's effective integration branch, or "".
func integrationBranch(ctx context.Context, tx *sql.Tx, project string) (string, error) {
	setting, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.IntegrationBranch)
	if err != nil || !gitref.ValidBranchName(setting.Value) {
		return "", err
	}
	return setting.Value, nil
}

type integrationPull struct {
	number int64
	head   string
}

// The current snapshot also holds observations retained after unenrollment.
const integrationEligible = ` FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE c.project_id=? AND v.state='open' AND v.base_ref<>? AND v.base_ref<>''
 AND c.number IN (SELECT value FROM json_each(?))`

func integrationPulls(ctx context.Context, tx *sql.Tx, project, branch string, queue []int64) ([]integrationPull, error) {
	const limit = 200
	restacks.mu.Lock()
	start := integrations.next[project]
	restacks.mu.Unlock()
	rows, err := tx.QueryContext(ctx, `SELECT c.number,v.head_sha,c.position`+integrationEligible+` AND c.position>=? ORDER BY c.position LIMIT ?`, project, branch, encoded(queue), start, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrationPull
	var next int64
	for i := 0; rows.Next(); i++ {
		var p integrationPull
		var position int64
		if err = rows.Scan(&p.number, &p.head, &position); err != nil {
			return nil, err
		}
		if i == limit {
			next = position
			break
		}
		if sha.MatchString(p.head) {
			out = append(out, p)
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// Move even when every earlier PR is already contained or still busy.
	restacks.mu.Lock()
	if next > 0 {
		integrations.next[project] = next
	} else {
		delete(integrations.next, project)
	}
	restacks.mu.Unlock()
	return out, nil
}

type integrationCandidate struct {
	target      IntegrationTarget
	capability  string
	projectName string
}

// integrationCandidates lists due attempts for one enabled project.
func integrationCandidates(ctx context.Context, tx *sql.Tx, project string, repository int64, capability string, queue []int64, now time.Time) ([]integrationCandidate, error) {
	branch, err := integrationBranch(ctx, tx, project)
	if err != nil || branch == "" {
		return nil, err
	}
	report, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.IntegrationReport)
	if err != nil {
		return nil, err
	}
	var name string
	if err = tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id=?`, project).Scan(&name); err != nil {
		return nil, err
	}
	pulls, err := integrationPulls(ctx, tx, project, branch, queue)
	if err != nil {
		return nil, err
	}
	var due []integrationCandidate
	for _, p := range pulls {
		target := IntegrationTarget{ProjectID: project, RepositoryID: repository, PullNumber: p.number, Head: p.head, Branch: branch}
		restacks.mu.Lock()
		record, tried := integrations.last[integrationKey(project, p.number, p.head)]
		restacks.mu.Unlock()
		tried = tried && record.branch == branch
		if !tried || !record.reported {
			target.ReportWorkflow = report.Value
		}
		if tried {
			switch record.outcome.Outcome {
			case "contained", "pushed":
				// A head the branch took stays taken.
				continue
			case "conflict":
				// Retried only once the branch moves, which is also how a
				// conflict resolved by hand is noticed.
				target.UnchangedTip = record.outcome.Tip
			case "ci_pending", "parent_pending":
				if now.Sub(record.at) < integrationCIPendingRetry {
					continue
				}
			default:
				if now.Sub(record.at) < integrationRetryAfter {
					continue
				}
			}
		}
		due = append(due, integrationCandidate{target: target, capability: capability, projectName: name})
	}
	return due, nil
}

// integrationPass runs the due attempts. It is part of the restack pass and
// shares its enablement, credential and push permission.
func (e *Engine) integrationPass(ctx context.Context, due []integrationCandidate, diagnostics io.Writer) {
	for _, c := range due {
		restacks.mu.Lock()
		integrator := e.integrators[c.capability]
		restacks.mu.Unlock()
		if integrator == nil || ctx.Err() != nil || !e.restackPushAllowed(ctx, c.capability, c.target.RepositoryID, diagnostics) {
			continue
		}
		project := c.target.ProjectID
		c.target.BeforePush = func(ctx context.Context) bool {
			return e.restackStillEnabled(ctx, project, diagnostics) && e.integrationStillWanted(ctx, c)
		}
		attemptCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		outcome, err := integrator(attemptCtx, c.target)
		cancel()
		if outcome.Outcome == "disabled" || outcome.Outcome == "unchanged" {
			continue
		}
		if err != nil {
			unreadDiagnostic(diagnostics, "Integration of PR #%d (%s) into %s failed: %v", c.target.PullNumber, project, c.target.Branch, err)
			outcome = IntegrationOutcome{Outcome: "failed"}
		}
		e.recordIntegration(c, outcome)
		if outcome.ReportError != "" {
			unreadDiagnostic(diagnostics, "Integration could not start %s on %s for PR #%d (%s): %s", c.target.ReportWorkflow, c.target.Branch, c.target.PullNumber, project, outcome.ReportError)
		}
		switch outcome.Outcome {
		case "pushed":
			if outcome.Contained {
				unreadDiagnostic(diagnostics, "Integration recorded PR #%d (%s) head %s in %s as %s without file changes: its content was marked %s.", c.target.PullNumber, project, c.target.Head, c.target.Branch, outcome.NewTip, IntegrationContainedTrailer)
				break
			}
			unreadDiagnostic(diagnostics, "Integration merged PR #%d (%s) head %s into %s as %s.", c.target.PullNumber, project, c.target.Head, c.target.Branch, outcome.NewTip)
		case "conflict":
			unreadDiagnostic(diagnostics, "Integration of PR #%d (%s) into %s conflicts in %s; left to its owner.", c.target.PullNumber, project, c.target.Branch, strings.Join(outcome.Conflicts, ", "))
		}
	}
}

func (e *Engine) recordIntegration(c integrationCandidate, outcome IntegrationOutcome) {
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	if len(integrations.last) > 4096 {
		clear(integrations.last)
	}
	key := integrationKey(c.target.ProjectID, c.target.PullNumber, c.target.Head)
	previous, had := integrations.last[key]
	had = had && previous.branch == c.target.Branch
	record := integrationRecord{branch: c.target.Branch, outcome: outcome, projectName: c.projectName, at: time.Now()}
	// A failed or skipped check never dispatches a report, but an earlier
	// check on this branch and head may already have started one.
	record.reported = had && previous.reported || c.target.ReportWorkflow != "" && outcome.Outcome != "failed" && outcome.Outcome != "skipped"
	switch {
	case outcome.Outcome == "failed" && had && previous.outcome.Outcome == "conflict":
		// Keep the owner's conflict notice; only a new result replaces it.
		record = previous
		record.at = time.Now()
	case outcome.Outcome == "failed" && had && previous.outcome.Outcome == "failed":
		record.failingSince = previous.failingSince
	case outcome.Outcome == "failed":
		record.failingSince = record.at
	}
	integrations.last[key] = record
}

func (e *Engine) integrationStillWanted(ctx context.Context, c integrationCandidate) bool {
	var wanted bool
	err := readOnly(ctx, e.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
		var err error
		wanted, err = integrationHeadWanted(ctx, tx, c.target, c.capability)
		return err
	})
	return err == nil && wanted
}

// Notices and pushes require a current integration target. A push also
// requires the same capability that prepared it.
func integrationHeadWanted(ctx context.Context, tx *sql.Tx, t IntegrationTarget, capability string) (bool, error) {
	branch, err := integrationBranch(ctx, tx, t.ProjectID)
	if err != nil || branch == "" || branch != t.Branch {
		return false, err
	}
	config, _, err := readConfiguration(ctx, tx, t.ProjectID)
	if err != nil || capability != "" && config.CapabilityID != capability {
		return false, err
	}
	var wanted bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1`+integrationEligible+` AND c.number=? AND v.head_sha=?)`, t.ProjectID, t.Branch, encoded(config.Queue), t.PullNumber, t.Head).Scan(&wanted)
	return wanted, err
}

// integrationBlocked lists PR heads the integration branch could not take,
// for the owner: a conflict at once, a repeated failure after an hour.
func integrationBlocked(now time.Time) []BlockedPull {
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	var out []BlockedPull
	for key, record := range integrations.last {
		project, rest, _ := strings.Cut(key, "#")
		number, head, _ := strings.Cut(rest, "@")
		var pull int64
		if _, err := fmt.Sscan(number, &pull); err != nil {
			continue
		}
		var text string
		switch {
		case record.outcome.Outcome == "conflict":
			tip := record.outcome.Tip
			if len(tip) > 12 {
				tip = tip[:12]
			}
			text = fmt.Sprintf("Integration blocked by conflict: FireController tried to merge this PR's head into the integration branch at %s and it conflicts in %s. Nothing was pushed for you. Either merge the head into that branch yourself and resolve the conflict, or, if you land its content there another way (a reconciled commit), add the line \"%s: %s\" to that commit's message: the next pass then records the head with a merge that changes no file. Push nothing more to this PR until the branch has its head: each new head conflicts again.", tip, strings.Join(record.outcome.Conflicts, ", "), IntegrationContainedTrailer, head)
		case record.outcome.Outcome == "failed" && now.Sub(record.failingSince) >= integrationFailingFor:
			text = "Integration blocked: FireController could not merge this PR's head into the integration branch for an hour (see the controller log). Merge it in yourself and push."
		default:
			continue
		}
		out = append(out, BlockedPull{ProjectID: project, ProjectName: record.projectName, PullNumber: pull, Head: head, Reason: "integration_blocked", RestackConflict: text, integrationBranch: record.branch})
	}
	return out
}
