package instancehealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// branchCIKind is a watched branch whose head CI is red: something merged or
// pushed there broke it, and every PR based on it inherits the break. The
// branches are each project's own setting (core.WatchedBranches); see
// docs/instance-health.md#watched-branch-ci.
const branchCIKind = "branch_ci_failed"

// A red branch is a warning to the operators at once and pushed once it has
// stayed red this long, so a flaky check rerun green inside it stays quiet.
const branchCIEscalate = time.Hour

// BranchCIReader reads a branch head, that commit's CI and its Actions runs.
// The GitHub source reader of the project's review capability provides all.
type BranchCIReader interface {
	BranchHead(ctx context.Context, repository, branch string) (string, error)
	CIResults(ctx context.Context, repository, head string) (reviewprovider.CIResultInventory, error)
	ActionsRunsForHead(ctx context.Context, repository string, repositoryID int64, head string) (reviewprovider.ActionsHeadInventory, error)
	FirstParent(ctx context.Context, repository, sha string) (string, error)
	ScheduledRuns(ctx context.Context, repository string, repositoryID int64, branch string) (reviewprovider.ScheduledRunPage, error)
	ScheduleSettled(ctx context.Context, repository string, repositoryID int64, branch, file string, failedAt time.Time) (bool, error)
}

// branchCIRecoveryDepth bounds the walk back from a still-running head of a
// red branch. Pushes can land faster than CI finishes, so the head itself is
// rarely finished; the newest finished commit behind it says whether the
// branch has recovered (FireController develop, 19 Dec 2026: green again at
// 4ee4c8580 while the alert stayed open for ten hours).
const branchCIRecoveryDepth = 8

// watchedPushChecks attributes only exact push evidence for this branch. A
// same-suite rerun cannot be joined to the reference check feed: that feed
// may still carry old jobs. Keep such workflows unresolved, independently of
// exact failures from other workflows and commit-status contexts.
func watchedPushChecks(inv reviewprovider.CIResultInventory, runs reviewprovider.ActionsHeadInventory, watch core.ProjectBranchWatch, branch, head string) (reviewprovider.CIResultInventory, bool) {
	invChecks := inv.Checks
	inv.Checks = nil
	if watch.RepositoryID <= 0 || runs.RepositoryID != watch.RepositoryID ||
		!strings.EqualFold(runs.Repository, watch.Repository) || runs.HeadSHA != head {
		return inv, true
	}
	latest := map[int64]reviewprovider.ActionsHeadRun{}
	suites := map[int64]int{}
	anomalousWorkflow := map[int64]bool{}
	incomplete := false
	for _, run := range runs.Runs {
		if run.Event != "push" {
			continue
		}
		if run.RepositoryID != watch.RepositoryID || !strings.EqualFold(run.Repository, watch.Repository) || run.HeadSHA != head ||
			run.ID <= 0 || run.CheckSuiteID <= 0 || run.WorkflowID <= 0 || run.RunNumber <= 0 || run.RunAttempt <= 0 || run.HeadBranch == "" {
			incomplete = true
			if run.CheckSuiteID > 0 {
				suites[run.CheckSuiteID]++
			}
			if run.WorkflowID > 0 && (run.HeadBranch == "" || run.HeadBranch == branch) {
				anomalousWorkflow[run.WorkflowID] = true
			}
			continue
		}
		// A reused suite is not a unique attribution even across branches.
		suites[run.CheckSuiteID]++
		if run.HeadBranch != branch {
			continue
		}
		old, seen := latest[run.WorkflowID]
		if !seen || run.RunNumber > old.RunNumber || run.RunNumber == old.RunNumber && run.RunAttempt > old.RunAttempt {
			latest[run.WorkflowID] = run
		} else if run.RunNumber == old.RunNumber && run.RunAttempt == old.RunAttempt {
			anomalousWorkflow[run.WorkflowID] = true
		}
	}
	selected := map[int64]bool{}
	for wf, run := range latest {
		if anomalousWorkflow[wf] || suites[run.CheckSuiteID] != 1 || run.RunAttempt != 1 ||
			run.Status != "completed" || run.Conclusion == "cancelled" || run.Conclusion == "stale" {
			incomplete = true
			continue
		}
		if run.Conclusion == "skipped" || run.Conclusion == "neutral" {
			continue
		}
		// A failed workflow can fail before any jobs report. We do not
		// manufacture a job label, but its successful siblings alone cannot
		// establish green. Exact failed job rows still report normally.
		incomplete = incomplete || run.Conclusion != "success"
		selected[run.CheckSuiteID] = false
	}
	for _, check := range invChecks {
		if _, ok := selected[check.SuiteID]; ok {
			if check.HeadSHA != head {
				incomplete = true
				continue
			}
			selected[check.SuiteID] = true
			inv.Checks = append(inv.Checks, check)
		}
	}
	for _, found := range selected {
		incomplete = incomplete || !found
	}
	return inv, incomplete
}

// branchVerdict is one head's CI: red names the failed checks; pending means
// not every check finished; neither with no checks means unknown.
type branchVerdict struct {
	failed []string // sorted: the failure set compared between passes
	// shown lists the same checks, earliest finished first: a failure that
	// stops other jobs early (one source check, then every race shard) leads.
	shown   []string
	pending bool
	checks  int
	passed  bool
}

// verdictOf judges the newest run of each check and the newest state of each
// commit status on one head. Cancelled, skipped and neutral are not failures:
// a superseded push cancels its runs.
func verdictOf(inv reviewprovider.CIResultInventory) branchVerdict {
	type run struct {
		at    time.Time
		id    int64
		fail  bool
		label string
		done  bool
		pass  bool
	}
	newest := map[string]run{}
	keep := func(key string, r run) {
		if old, ok := newest[key]; !ok || r.at.After(old.at) || r.at.Equal(old.at) && r.id > old.id {
			newest[key] = r
		}
	}
	for _, c := range inv.Checks {
		at := c.StartedAt
		if c.CompletedAt.After(at) {
			at = c.CompletedAt
		}
		switch c.Conclusion {
		case "failure", "timed_out", "startup_failure":
			keep(fmt.Sprintf("check:%d:%d:%s", c.SuiteID, c.AppID, c.Name), run{at, c.ID, true, c.Name, c.Status == "completed", false})
		default:
			keep(fmt.Sprintf("check:%d:%d:%s", c.SuiteID, c.AppID, c.Name), run{at, c.ID, false, c.Name, c.Status == "completed", c.Conclusion == "success"})
		}
	}
	for _, s := range inv.Statuses {
		keep("status:"+s.Context, run{s.UpdatedAt, s.ID, s.State == "failure" || s.State == "error", s.Context, s.State != "pending", s.State == "success"})
	}
	var v branchVerdict
	var failedRuns []run
	for _, r := range newest {
		v.checks++
		if !r.done {
			v.pending = true
			continue
		}
		v.passed = v.passed || r.pass
		if r.fail {
			v.failed = append(v.failed, r.label)
			failedRuns = append(failedRuns, r)
		}
	}
	sort.Strings(v.failed)
	v.failed = slices.Compact(v.failed)
	sort.Slice(failedRuns, func(i, j int) bool {
		if !failedRuns[i].at.Equal(failedRuns[j].at) {
			return failedRuns[i].at.Before(failedRuns[j].at)
		}
		return failedRuns[i].label < failedRuns[j].label
	})
	for _, r := range failedRuns {
		if !slices.Contains(v.shown, r.label) {
			v.shown = append(v.shown, r.label)
		}
	}
	return v
}

func branchSubject(project, branch string) string { return project + " " + branch }

// branchStatePrefix keys each watched branch's persisted state in metadata,
// so a restart (every deploy) keeps the last green head and the failure set
// the operators were last told about.
const branchStatePrefix = "instance_health:branch_ci:"

// branchState is one watched branch's last head seen green and the failed
// checks of its current red streak (empty while not red).
type branchState struct {
	Green          string               `json:"green,omitempty"`
	Failed         []string             `json:"failed,omitempty"`
	PendingContact *branchContactNotice `json:"pending_contact,omitempty"`
}

// The pending notice retains the last verified transition independently of the
// latest observation. Its stable key and its inbox projection settle together.
const branchContactMaxChecks = 1000

type branchContactNotice struct {
	Head       string   `json:"head,omitempty"`
	Failed     []string `json:"failed,omitempty"`
	Transition string   `json:"transition"`
}

// branchCI reads every watched branch head and returns the branch_ci_failed
// finding. A branch that cannot be read or is still running keeps its issue
// as it is; only a finished green head or a branch no longer watched clears it.
func (m *Monitor) branchCI(ctx context.Context) finding {
	f := finding{kind: branchCIKind, keep: map[string]bool{}}
	var watches []core.ProjectBranchWatch
	var unreadable map[string]bool
	states, stored := map[string]branchState{}, map[string]string{}
	redHeads := map[string]string{}
	contacts := map[string]string{}
	var scheduled []string // open scheduled-workflow subjects
	if err := m.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		if watches, unreadable, err = core.WatchedBranchRoster(ctx, tx); err != nil {
			return err
		}
		for _, w := range watches {
			if contacts[w.ProjectID], err = inbox.RoleHolder(ctx, tx, w.ProjectID, inbox.RoleContact); err != nil {
				return err
			}
		}
		scheduled = nil
		open, err := openIssues(ctx, tx, branchCIKind)
		if err != nil {
			return err
		}
		for _, issue := range open {
			if scheduledIssue(issue) {
				scheduled = append(scheduled, issue.Subject)
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT key,value FROM metadata WHERE key LIKE 'instance\_health:branch\_ci:%' ESCAPE '\'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key, value string
			if err = rows.Scan(&key, &value); err != nil {
				return err
			}
			subject := strings.TrimPrefix(key, branchStatePrefix)
			stored[subject] = value
			var state branchState
			if json.Unmarshal([]byte(value), &state) == nil {
				states[subject] = state
			}
		}
		return rows.Err()
	}); err != nil {
		m.config.Report(err)
		return f
	}
	if len(unreadable) != 0 {
		m.config.Report(core.Fail("storage_unavailable", "Stored watched branches are unavailable for some projects.", 500))
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	// Verdicts are applied only after every branch was read; judged records
	// the head each was judged on, so a branch that moved meanwhile is kept.
	type judgedHead struct {
		w       core.ProjectBranchWatch
		branch  string
		head    string
		before  branchState
		had     bool
		problem int
	}
	var judged []judgedHead
	for _, w := range watches {
		reader := m.config.BranchCI(ctx, w.ProjectID)
		for _, branch := range w.Branches {
			subject := branchSubject(w.ProjectID, branch)
			if reader == nil || ctx.Err() != nil {
				f.keep[subject] = true
				continue
			}
			head, err := reader.BranchHead(ctx, w.Repository, branch)
			if err != nil {
				f.keep[subject] = true
				continue
			}
			v, ok := headVerdict(ctx, reader, w, branch, head)
			if !ok {
				f.keep[subject] = true
				continue
			}
			state, had := states[subject]
			record := judgedHead{w: w, branch: branch, head: head, before: state, had: had, problem: -1}
			if len(v.failed) == 0 && (v.pending || !v.passed) && len(state.Failed) > 0 {
				// A red branch whose head is still running: judge it by the
				// newest finished commit behind the head instead.
				if green, found := recoveredBehind(ctx, reader, w, branch, head, state.Green); found {
					states[subject] = branchState{Green: green}
					judged = append(judged, record)
					continue
				}
			}
			if len(v.failed) > 0 && len(state.Failed) == 0 {
				// Pushes land faster than CI finishes, so the last head seen
				// green can be far behind a newer green commit; name the
				// newest one as the start of the break (19 Dec 2026: alert
				// said 7d947cae while 7ed96a776 had passed).
				if green, found := newestGreenBehind(ctx, reader, w, branch, head, state.Green); found {
					state.Green = green
				}
			}
			switch {
			case len(v.failed) > 0:
				// A new failure set while already red is a new break: tell
				// the operators again (7e26126 then a474836, 12 Dec 2026).
				changed := len(state.Failed) > 0 && !slices.Equal(state.Failed, v.failed)
				state.Failed = v.failed
				redHeads[subject] = head
				o := observation{kind: branchCIKind, subject: subject, severity: "warning", escalate: branchCIEscalate, renotify: changed, detail: branchDetail(w, branch, head, state.Green, v.shown)}
				if contact := contacts[w.ProjectID]; contact != "" {
					// A red branch is the project's work, not an instance
					// fault: its contact owns it, with no banner and no push.
					o.project, o.recipient, o.escalate = w.ProjectID, contact, 0
				}
				record.problem = len(f.problems)
				f.problems = append(f.problems, o)
			case v.pending || !v.passed:
				f.keep[subject] = true
			default:
				state = branchState{Green: head}
			}
			states[subject] = state
			if !f.keep[subject] {
				judged = append(judged, record)
			}
		}
	}
	// Late fail-closed check: a branch that moved while later branches were
	// read keeps its issue and state as they were; the next pass judges its
	// new head. This narrows the window; it is not provider atomicity.
	dropped := map[int]bool{}
	for _, j := range judged {
		subject := branchSubject(j.w.ProjectID, j.branch)
		reader := m.config.BranchCI(ctx, j.w.ProjectID)
		var head string
		var err error
		if reader != nil && ctx.Err() == nil {
			head, err = reader.BranchHead(ctx, j.w.Repository, j.branch)
		}
		if reader != nil && ctx.Err() == nil && err == nil && head == j.head {
			continue
		}
		f.keep[subject] = true
		if j.had {
			states[subject] = j.before
		} else {
			delete(states, subject)
		}
		delete(redHeads, subject)
		if j.problem >= 0 {
			dropped[j.problem] = true
		}
	}
	if len(dropped) > 0 {
		kept := f.problems[:0]
		for i, o := range f.problems {
			if !dropped[i] {
				kept = append(kept, o)
			}
		}
		f.problems = kept
	}
	// Scheduled runs get their own budget: slow push reads must not hide them.
	scheduledCtx, stop := context.WithTimeout(parent, time.Minute)
	defer stop()
	for _, w := range watches {
		for _, branch := range w.Branches {
			m.scheduledCI(scheduledCtx, w, branch, contacts[w.ProjectID], scheduled, &f)
		}
	}
	f.branches = &branchFindings{watches: watches, states: states, stored: stored, redHeads: redHeads, unreadable: unreadable}
	f.ok = true
	return f
}

// headVerdict reads one commit's own push CI on the branch. ok is false when
// it cannot be read.
func headVerdict(ctx context.Context, reader BranchCIReader, w core.ProjectBranchWatch, branch, head string) (branchVerdict, bool) {
	inv, err := reader.CIResults(ctx, w.Repository, head)
	if err != nil || !strings.EqualFold(inv.Repository, w.Repository) || inv.HeadSHA != head {
		return branchVerdict{}, false
	}
	v := verdictOf(inv)
	if len(inv.Checks) > 0 || w.RepositoryID > 0 && v.passed && !v.pending && len(v.failed) == 0 {
		// A candidate-green status-only sample can precede the first check
		// of a queued push. For a bound repository, confirm Actions once also
		// in that case; an already red, pending or empty status-only sample
		// cannot clear a warning and needs no extra read.
		runs, err := reader.ActionsRunsForHead(ctx, w.Repository, w.RepositoryID, head)
		if err != nil {
			runs = reviewprovider.ActionsHeadInventory{}
		}
		filtered, incomplete := watchedPushChecks(inv, runs, w, branch, head)
		v = verdictOf(filtered)
		v.pending = v.pending || incomplete
	}
	return v, true
}

// recoveredBehind walks first parents back from a running head and returns
// the newest finished commit if it is green. A finished red commit, an
// unreadable step, the last green head already known, or the depth bound
// stops the walk without a recovery.
func recoveredBehind(ctx context.Context, reader BranchCIReader, w core.ProjectBranchWatch, branch, head, lastGreen string) (string, bool) {
	at := head
	for range branchCIRecoveryDepth {
		parent, err := reader.FirstParent(ctx, w.Repository, at)
		if err != nil || parent == "" || parent == lastGreen || ctx.Err() != nil {
			return "", false
		}
		v, ok := headVerdict(ctx, reader, w, branch, parent)
		if !ok || len(v.failed) > 0 {
			return "", false
		}
		if !v.pending && v.passed {
			return parent, true
		}
		at = parent
	}
	return "", false
}

// newestGreenBehind walks first parents back from a newly red head and
// returns the newest finished green commit, passing over running, cancelled
// and red ones. The last green head already known, an unreadable step or the
// depth bound stops the walk.
func newestGreenBehind(ctx context.Context, reader BranchCIReader, w core.ProjectBranchWatch, branch, head, lastGreen string) (string, bool) {
	at := head
	for range branchCIRecoveryDepth {
		parent, err := reader.FirstParent(ctx, w.Repository, at)
		if err != nil || parent == "" || parent == lastGreen || ctx.Err() != nil {
			return "", false
		}
		if v, ok := headVerdict(ctx, reader, w, branch, parent); !ok {
			return "", false
		} else if len(v.failed) == 0 && !v.pending && v.passed {
			return parent, true
		}
		at = parent
	}
	return "", false
}

type branchFindings struct {
	watches          []core.ProjectBranchWatch
	states           map[string]branchState
	stored, redHeads map[string]string
	unreadable       map[string]bool
	contactErr       error
}

// reconcileBranchStates persists the observation separately from its Inbox
// projection. A refused projection cannot roll back the branch warning or an
// independent branch. A pending notice is retried only with current evidence.
func reconcileBranchStates(ctx context.Context, tx *sql.Tx, ops operators, observed *branchFindings, current map[string]bool, held map[string]bool, now time.Time) error {
	watches, states, stored, redHeads := observed.watches, observed.states, observed.stored, observed.redHeads
	watched := map[string]bool{}
	for _, w := range watches {
		for _, branch := range w.Branches {
			watched[branchSubject(w.ProjectID, branch)] = true
		}
	}
	for _, subject := range slices.Sorted(maps.Keys(states)) {
		state := states[subject]
		if !watched[subject] || !current[subject] || heldBranchSubject(subject, held) {
			continue
		}
		key := branchStatePrefix + subject
		var before branchState
		_ = json.Unmarshal([]byte(stored[subject]), &before)
		head := redHeads[subject]
		state.PendingContact = before.PendingContact
		switch {
		case len(state.Failed) == 0 && (len(before.Failed) > 0 || before.PendingContact != nil && len(before.PendingContact.Failed) > 0):
			// Confirmed recovery supersedes an undelivered notice.
			state.PendingContact = &branchContactNotice{Transition: stamp(now)}
		case head != "" && state.PendingContact != nil && state.PendingContact.Head == head:
			// A later partial inventory cannot erase already verified facts on
			// this same head before Inbox has accepted their notice.
			failed := append(slices.Clone(state.PendingContact.Failed), state.Failed...)
			slices.Sort(failed)
			pending := *state.PendingContact
			failed = slices.Compact(failed)
			pending.Failed = failed[:min(len(failed), branchContactMaxChecks)]
			state.PendingContact = &pending
		case head != "" && (!slices.Equal(before.Failed, state.Failed) || state.PendingContact != nil):
			state.PendingContact = &branchContactNotice{Head: head, Failed: state.Failed[:min(len(state.Failed), branchContactMaxChecks)], Transition: stamp(now)}
		}
		if state.PendingContact == nil && state.Green == before.Green && slices.Equal(state.Failed, before.Failed) {
			continue
		}
		raw, err := json.Marshal(state)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value)
 SELECT ?,? WHERE ?='' OR EXISTS(SELECT 1 FROM metadata WHERE key=?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE metadata.value=?`,
			key, string(raw), stored[subject], key, stored[subject])
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		pending := state.PendingContact
		if changed == 0 || pending == nil || len(pending.Failed) != 0 && head == "" {
			continue
		}
		project, branch, _ := strings.Cut(subject, " ")
		if _, err := tx.ExecContext(ctx, "SAVEPOINT branch_contact_notice"); err != nil {
			return err
		}
		err = func() error {
			if err := publishBranchContact(ctx, tx, ops, project, branch, pending); err != nil {
				return err
			}
			state.PendingContact = nil
			settled, err := json.Marshal(state)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, "UPDATE metadata SET value=? WHERE key=?", string(settled), key)
			return err
		}()
		if err != nil {
			if _, cleanup := tx.ExecContext(ctx, "ROLLBACK TO branch_contact_notice"); cleanup != nil {
				return errors.Join(err, cleanup)
			}
			if observed.contactErr == nil {
				observed.contactErr = core.Fail("storage_unavailable", "A watched branch contact notice is pending retry.", 500)
			}
		}
		if _, err := tx.ExecContext(ctx, "RELEASE branch_contact_notice"); err != nil {
			return err
		}
	}
	for subject := range stored {
		if watched[subject] || current[subject] || heldBranchSubject(subject, held) {
			continue
		}
		project, branch, _ := strings.Cut(subject, " ")
		if err := inbox.WithdrawContactRed(ctx, tx, project, branch); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=? AND value=?`, branchStatePrefix+subject, stored[subject]); err != nil {
			return err
		}
	}
	return nil
}

func publishBranchContact(ctx context.Context, tx *sql.Tx, ops operators, project, branch string, pending *branchContactNotice) error {
	if err := inbox.WithdrawContactRed(ctx, tx, project, branch); err != nil || len(pending.Failed) == 0 {
		return err
	}
	worker, quiet, err := inbox.ContactFeedRecipient(ctx, tx, project)
	if err != nil || worker == "" || project == ops.home && slices.Contains(ops.workers, worker) {
		return err
	}
	scope := core.Scope{ProjectID: project, PrincipalID: servicePrincipal}
	return inbox.PublishContactRed(ctx, tx, scope, worker, branch, pending.Head, pending.Transition, pending.Failed, quiet)
}

// branchDetail is the one message for every project's red branch: the red
// head, its failed checks, and the last green head with the compare link of
// the break, or plainly that no green head has been seen yet.
func branchDetail(w core.ProjectBranchWatch, branch, head, green string, failed []string) string {
	names := failed
	if len(names) > 3 {
		names = append(append([]string{}, names[:3]...), fmt.Sprintf("%d more", len(failed)-3))
	}
	detail := fmt.Sprintf("%s branch %s is red at %s: %s failed.", w.ProjectName, branch, head[:12], strings.Join(names, ", "))
	switch {
	case green != "" && green != head:
		detail += fmt.Sprintf(" Last green %s; compare the observed commits: https://github.com/%s/compare/%s...%s .", green[:12], w.Repository, green[:12], head[:12])
	case green == "":
		detail += " FireController has not seen this branch green yet, so there is no last-green comparison."
	}
	return detail + " Check the base branch before attributing a failure to a PR that targets it."
}
