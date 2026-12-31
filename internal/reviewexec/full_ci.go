package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Full CI on review close: a project whose CI runs only quick checks on some
// PRs (for example stacked ones) marks such a head with a pending commit
// status (settings.review.full_ci_status). Once the PR's reviews close,
// FireController adds the full-CI label (settings.review.full_ci_label) and
// reruns the CI workflow that reported pending on this comparison
// (settings.review.full_ci_workflow), which reads the label and runs the full
// checks. It does this once per exact head; a new head whose reviews close
// again gets its own run. The label comes off once the head's status is no
// longer pending, so later pushes start quick again. A run that cannot be
// started reaches the PR's review owner. settings.review.full_ci_more adds
// further workflow, label and status sets; each is handled on its own, keyed
// by its status. See docs/review-source.md#full-ci-on-review-close.

// FullCITarget is one queued PR head to look at.
type FullCITarget struct {
	ProjectID    string
	RepositoryID int64
	PullNumber   int64
	Head         string
	Workflow     string
	Label        string
	Status       string
	// ReviewsClosed: the PR's review lanes are closed, as on the queue's
	// Review closed badge. Without it the runner only tidies the label.
	ReviewsClosed bool
	// Rerun: start the full run if the head's status is still pending.
	Rerun bool
	// Labelled: this process added the label for this PR.
	Labelled bool
	// StackWaiting: the PR sits deeper in its stack than
	// settings.review.full_ci_stack_depth allows, so a pending head waits
	// for its place instead of being labelled and rerun.
	StackWaiting bool
}

// FullCIOutcome: started (label added, run rerun), waiting (label added; the
// head's run is still going), no_run (label added but no run could be tied
// to this comparison's pending report), not_pending (the status
// is set and not pending: the full checks already reported), no_status (the
// head has no such status, so CI ran its full checks or has not reported),
// unlabelled (the label was removed: the status is no longer pending, or the
// PR's reviews reopened), stale_merge (the finished status names an older test
// merge than the PR's current one; any label this process added is removed),
// stack_waiting (reviews closed and the status pending, but the PR is deeper in
// its stack than settings.review.full_ci_stack_depth; its run starts once it
// moves up).
// State is the status read.
type FullCIOutcome struct {
	Outcome string
	State   string
}

// FullCIRunner talks to GitHub for one capability.
type FullCIRunner func(context.Context, FullCITarget) (FullCIOutcome, error)

// SetFullCIRunner installs the runner for one capability.
func (e *Engine) SetFullCIRunner(capabilityID string, r FullCIRunner) {
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	if e.fullCIRunners == nil {
		e.fullCIRunners = map[string]FullCIRunner{}
	}
	e.fullCIRunners[capabilityID] = r
}

type fullCIRecord struct {
	outcome     string
	projectName string
	at          time.Time
	// eligibleSince: reviews closed with the status pending and no run
	// started yet. startedAt: when the full run was started.
	// A head is started at most once per process, so a run that never
	// reports cannot loop.
	eligibleSince, startedAt time.Time
	lastError                string
}

// fullCI remembers each head's latest look per status, and which PRs carry
// a label because of this process (project#pull|label -> head).
// stackWait holds PRs whose head waits for its place in its stack
// (project#pull -> head), for the queue's cards.
var fullCI = struct {
	last      map[string]fullCIRecord
	labelled  map[string]string
	stackWait map[string]string
}{last: map[string]fullCIRecord{}, labelled: map[string]string{}, stackWait: map[string]string{}}

// Only projects with another page need a cursor. Like fullCI, guarded by restacks.mu.
var fullCINextPosition = map[string]int64{}

const (
	fullCIPageSize = 100
	// A head is looked at again after this; a pending one sooner.
	fullCIRecheck        = 10 * time.Minute
	fullCIPendingRecheck = 3 * time.Minute
	// A full run that has not started this long after reviews closed, or
	// has not reported this long after it started, reaches the PR's owner.
	fullCIStartOverdue  = 2 * time.Hour
	fullCIReportOverdue = 4 * time.Hour
)

// fullCIKey is project#pull@head|status: one look per head and full-CI set.
func fullCIKey(project string, pull int64, head, status string) string {
	return restackKey(project, pull, head) + "|" + status
}

func fullCIPullKey(project string, pull int64, label string) string {
	return fmt.Sprintf("%s#%d|%s", project, pull, label)
}

type fullCISettings struct{ workflow, label, status string }

// readFullCISets returns the project's full-CI sets: the one the three
// settings name, when all are set, then each of settings.review.full_ci_more.
// A further set that repeats an earlier label or status is left out.
func readFullCISets(ctx context.Context, tx *sql.Tx, project string) ([]fullCISettings, error) {
	var first fullCISettings
	for key, dst := range map[string]*string{settingsmodel.FullCIWorkflow: &first.workflow, settingsmodel.FullCILabel: &first.label, settingsmodel.FullCIStatus: &first.status} {
		setting, err := opvars.ReadSetting(ctx, tx, project, key)
		if err != nil {
			return nil, err
		}
		*dst = setting.Value
	}
	var out []fullCISettings
	if first.enabled() {
		out = append(out, first)
	}
	more, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.FullCIMore)
	if err != nil {
		return nil, err
	}
	sets, err := settingsmodel.ParseFullCISets(more.Value)
	if err != nil {
		return nil, err
	}
	for _, set := range sets {
		s := fullCISettings{workflow: set.Workflow, label: set.Label, status: set.Status}
		if !slices.ContainsFunc(out, func(o fullCISettings) bool { return o.label == s.label || o.status == s.status }) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (s fullCISettings) enabled() bool { return s.workflow != "" && s.label != "" && s.status != "" }

type fullCICandidate struct {
	target      FullCITarget
	capability  string
	projectName string
}

// fullCICandidates lists the heads due a look in one project: queued open
// PRs whose reviews are closed, and PRs this process labelled.
func (e *Engine) fullCICandidates(ctx context.Context, tx *sql.Tx, project string, repository int64, now time.Time) ([]fullCICandidate, error) {
	sets, err := readFullCISets(ctx, tx, project)
	if err != nil || len(sets) == 0 {
		return nil, err
	}
	config, _, err := readConfiguration(ctx, tx, project)
	if err != nil || config.CapabilityID == "" || len(config.Queue) == 0 {
		return nil, err
	}
	var name string
	if err = tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id=?`, project).Scan(&name); err != nil {
		return nil, err
	}
	restacks.mu.Lock()
	start := fullCINextPosition[project]
	restacks.mu.Unlock()
	rows, err := tx.QueryContext(ctx, `SELECT c.number,v.head_sha,c.position FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE c.project_id=? AND v.state='open'
 AND c.number IN (SELECT value FROM json_each(?))
 AND c.position>=? ORDER BY c.position LIMIT ?`, project, encoded(config.Queue), start, fullCIPageSize+1)
	if err != nil {
		return nil, err
	}
	heads := map[int64]string{}
	var numbers []int64
	var next int64
	for count := 0; rows.Next(); count++ {
		var number, position int64
		var head string
		if err = rows.Scan(&number, &head, &position); err != nil {
			rows.Close()
			return nil, err
		}
		if count == fullCIPageSize {
			next = position
			break
		}
		if sha.MatchString(head) {
			heads[number] = head
			numbers = append(numbers, number)
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// Move past open PRs even if none have closed lanes. Otherwise a
	// permanent prefix of active reviews starves every later PR.
	restacks.mu.Lock()
	if next > 0 {
		fullCINextPosition[project] = next
	} else {
		delete(fullCINextPosition, project)
	}
	restacks.mu.Unlock()
	if len(numbers) == 0 {
		return nil, nil
	}
	incoming, err := readIncomingRouteProgress(ctx, tx, project, numbers)
	if err != nil {
		return nil, err
	}
	limit, err := readFullCIStackDepth(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	var depths map[int64]int
	if limit > 0 {
		if depths, err = fullCIStackDepths(ctx, tx, project, repository, config.Queue); err != nil {
			return nil, err
		}
	}
	var due []fullCICandidate
	for _, number := range numbers {
		head := heads[number]
		deep := limit > 0 && depths[number] > limit
		closed, read := false, false
		for _, set := range sets {
			restacks.mu.Lock()
			record, seen := fullCI.last[fullCIKey(project, number, head, set.status)]
			_, labelled := fullCI.labelled[fullCIPullKey(project, number, set.label)]
			restacks.mu.Unlock()
			target := FullCITarget{ProjectID: project, RepositoryID: repository, PullNumber: number, Head: head,
				Workflow: set.workflow, Label: set.label, Status: set.status, Labelled: labelled}
			// A PR that moved up into its stack's first PRs gets its look now.
			movedUp := record.outcome == "stack_waiting" && !deep
			if seen && !movedUp {
				wait := fullCIRecheck
				if record.outcome == "waiting" || record.outcome == "no_run" || record.outcome == "started" || record.outcome == "failed" {
					wait = fullCIPendingRecheck
				}
				if record.outcome == "not_pending" && !labelled || now.Sub(record.at) < wait {
					continue
				}
			}
			if !read {
				item, err := e.readRoundProgressItem(ctx, tx, project, number, roundProgressView{fixes: true}, false, incoming[number])
				if storedRecordRefused(err) {
					// Its own row can't be read; the other PRs still get their look.
					e.noteUnreadable(project, number, "", err)
					break
				} else if err != nil {
					return nil, err
				}
				closed, read = pullMergeReviewClosed(item, config.Channels), true
			}
			target.ReviewsClosed = closed
			target.Rerun = target.ReviewsClosed && record.startedAt.IsZero()
			// A run already labelled for this PR finishes where it is.
			target.StackWaiting = deep && !labelled
			if !target.ReviewsClosed && !labelled {
				restacks.mu.Lock()
				delete(fullCI.stackWait, fullCIStackKey(project, number))
				restacks.mu.Unlock()
				continue
			}
			due = append(due, fullCICandidate{target: target, capability: config.CapabilityID, projectName: name})
		}
	}
	return due, nil
}

// fullCIPass looks at every enabled project's due heads.
func (e *Engine) fullCIPass(ctx context.Context, diagnostics io.Writer) {
	restacks.mu.Lock()
	installed := len(e.fullCIRunners) > 0
	restacks.mu.Unlock()
	if !installed {
		return
	}
	now := time.Now()
	var due []fullCICandidate
	err := readOnly(ctx, e.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
		// A restored instance changes nothing on GitHub until released.
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metadata WHERE (key='restore:provider_state' AND value='held') OR (key='restore:state' AND value='inactive'))`).Scan(&held); err != nil || held {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT p.id,p.github_repository_id FROM projects p
 WHERE EXISTS(SELECT 1 FROM review_execution_config c WHERE c.project_id=p.id)
 AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id)
 ORDER BY p.id`)
		if err != nil {
			return err
		}
		type project struct {
			id         string
			repository int64
		}
		var projects []project
		for rows.Next() {
			var p project
			if err = rows.Scan(&p.id, &p.repository); err != nil {
				rows.Close()
				return err
			}
			projects = append(projects, p)
		}
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, p := range projects {
			found, err := e.fullCICandidates(ctx, tx, p.id, p.repository, now)
			if err != nil {
				unreadDiagnostic(diagnostics, "Full CI on review close could not list PRs for project %s: %v", p.id, err)
				continue
			}
			due = append(due, found...)
		}
		return nil
	})
	if err != nil {
		unreadDiagnostic(diagnostics, "Full CI on review close could not list candidates: %v", err)
		return
	}
	for _, c := range due {
		restacks.mu.Lock()
		runner := e.fullCIRunners[c.capability]
		restacks.mu.Unlock()
		if runner == nil || ctx.Err() != nil {
			continue
		}
		attemptCtx, cancel := context.WithTimeout(ctx, time.Minute)
		outcome, err := runner(attemptCtx, c.target)
		cancel()
		e.recordFullCI(c, outcome, err, diagnostics)
	}
}

func (e *Engine) recordFullCI(c fullCICandidate, outcome FullCIOutcome, err error, diagnostics io.Writer) {
	t := c.target
	now := time.Now()
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	if len(fullCI.last) > 4096 {
		clear(fullCI.last)
	}
	if len(fullCI.stackWait) > 4096 {
		clear(fullCI.stackWait)
	}
	key := fullCIKey(t.ProjectID, t.PullNumber, t.Head, t.Status)
	record := fullCI.last[key]
	record.projectName, record.at = c.projectName, now
	pull := fullCIPullKey(t.ProjectID, t.PullNumber, t.Label)
	if outcome.Outcome == "waiting" || outcome.Outcome == "no_run" || outcome.Outcome == "started" {
		fullCI.labelled[pull] = t.Head
	}
	if err != nil {
		record.outcome, record.lastError = "failed", err.Error()
		if t.ReviewsClosed && t.Rerun && record.eligibleSince.IsZero() {
			record.eligibleSince = now
		}
		fullCI.last[key] = record
		unreadDiagnostic(diagnostics, "Full CI on review close for PR #%d (%s) head %s failed: %v", t.PullNumber, t.ProjectID, t.Head, err)
		return
	}
	record.outcome, record.lastError = outcome.Outcome, ""
	if outcome.Outcome == "stack_waiting" {
		fullCI.stackWait[fullCIStackKey(t.ProjectID, t.PullNumber)] = t.Head
	} else {
		delete(fullCI.stackWait, fullCIStackKey(t.ProjectID, t.PullNumber))
	}
	switch outcome.Outcome {
	case "started":
		record.startedAt = now
		unreadDiagnostic(diagnostics, "Full CI on review close: labelled PR #%d (%s) %q and reran %s for head %s.", t.PullNumber, t.ProjectID, t.Label, t.Workflow, t.Head)
	case "waiting", "no_run":
		if record.eligibleSince.IsZero() {
			record.eligibleSince = now
		}
	case "stack_waiting":
		// Waiting for its place is not overdue.
		record.eligibleSince = time.Time{}
	case "unlabelled":
		delete(fullCI.labelled, pull)
		// A reopened review no longer owes a run. Preserve startedAt
		// so closing it again cannot rerun the same head twice.
		record.eligibleSince = time.Time{}
		switch outcome.State {
		case "pending":
		case "":
			record.outcome = "no_status"
		default:
			record.outcome = "not_pending"
		}
	case "stale_merge":
		delete(fullCI.labelled, pull)
	}
	fullCI.last[key] = record
}

// fullCIBlocked lists heads whose full run is overdue, for the PR's owner.
func fullCIBlocked(now time.Time) []BlockedPull {
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	var out []BlockedPull
	// One entry per head: a second overdue set adds its text to the first.
	index := map[string]int{}
	for _, key := range slices.Sorted(maps.Keys(fullCI.last)) {
		record := fullCI.last[key]
		project, rest, _ := strings.Cut(key, "#")
		number, rest, _ := strings.Cut(rest, "@")
		head, status, _ := strings.Cut(rest, "|")
		var pull int64
		if _, err := fmt.Sscan(number, &pull); err != nil {
			continue
		}
		var text string
		switch {
		case record.outcome == "not_pending" || record.outcome == "no_status" || record.outcome == "unlabelled" || record.outcome == "stack_waiting":
			continue
		case record.startedAt.IsZero() && !record.eligibleSince.IsZero() && now.Sub(record.eligibleSince) >= fullCIStartOverdue:
			if record.outcome == "no_run" {
				text = fmt.Sprintf("Full CI not started (%s). FireController could not match the pending status to a run on this PR's current head and base. It will keep checking. Push a new commit to start checks on this comparison. If the workflow runs on base changes, you can also retarget the PR to another branch and straight back.", status)
				break
			}
			why := "the CI run on this head has not finished"
			if record.lastError != "" {
				why = "GitHub refused: " + record.lastError
			}
			text = fmt.Sprintf("Full CI not started (%s): this PR's reviews closed %s ago but FireController could not start its full checks (%s). It keeps retrying. To start them yourself, add the full-CI label and rerun the PR's CI.", status, now.Sub(record.eligibleSince).Round(time.Minute), why)
		case record.outcome == "stale_merge":
			text = "Full CI is for an older merge (" + status + "): this PR's base moved after its full checks ran, so they do not cover its current test merge, and rerunning that run would only repeat the old merge. Push to the PR, or retarget it to another branch and straight back, to run them on the current merge."
		case !record.startedAt.IsZero() && now.Sub(record.startedAt) >= fullCIReportOverdue:
			text = fmt.Sprintf("Full CI not reported (%s): FireController started this PR's full checks %s ago and the head's full-CI status is still pending. Check the PR's CI run.", status, now.Sub(record.startedAt).Round(time.Minute))
		default:
			continue
		}
		headKey := restackKey(project, pull, head)
		if i, ok := index[headKey]; ok {
			out[i].RestackConflict += " " + text
			continue
		}
		index[headKey] = len(out)
		out = append(out, BlockedPull{ProjectID: project, ProjectName: record.projectName, PullNumber: pull, Head: head, Reason: "full_ci_not_started", RestackConflict: text})
	}
	return out
}
