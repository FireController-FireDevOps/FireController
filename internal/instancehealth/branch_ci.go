package instancehealth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/inbox"
	"github.com/benhook1013/FireController/internal/reviewprovider"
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
}

// ownChecks keeps only the check runs of the branch's own CI: Actions runs
// triggered by a push to it. Everything else GitHub files under the head is
// left out by construction, whatever its kind: workflow_run callbacks of PRs
// (filed under the default branch head), GitHub-managed dynamic runs such as
// Automatic Dependency Submission failing on a registry 429 (FireMUD develop,
// 12 Dec 2026), other apps' check runs and any kind GitHub adds later.
// Commit statuses stay: a project posts them on purpose.
func ownChecks(inv reviewprovider.CIResultInventory, runs reviewprovider.ActionsHeadInventory, branch string) (reviewprovider.CIResultInventory, map[int64]reviewprovider.ActionsHeadRun, bool) {
	push := map[int64]reviewprovider.ActionsHeadRun{}
	for _, r := range runs.Runs {
		if r.Event == "push" && r.HeadBranch == branch {
			if prior, found := push[r.CheckSuiteID]; found && prior.WorkflowID != r.WorkflowID {
				return reviewprovider.CIResultInventory{}, nil, false
			}
			if prior, found := push[r.CheckSuiteID]; !found || newerBranchRun(r, prior) {
				push[r.CheckSuiteID] = r
			}
		}
	}
	checks := make([]reviewprovider.CICheckRun, 0, len(inv.Checks))
	for _, c := range inv.Checks {
		if _, found := push[c.SuiteID]; found {
			checks = append(checks, c)
		}
	}
	inv.Checks = checks
	return inv, push, true
}

// branchVerdict is one head's CI: red names the failed checks; pending means
// not every check finished; neither with no checks means unknown.
type branchVerdict struct {
	failed  []string
	pending bool
	checks  int
}

func newerBranchRun(a, b reviewprovider.ActionsHeadRun) bool {
	if a.RunNumber != b.RunNumber {
		return a.RunNumber > b.RunNumber
	}
	if a.RunAttempt != b.RunAttempt {
		return a.RunAttempt > b.RunAttempt
	}
	if a.ID != b.ID {
		return a.ID > b.ID
	}
	return a.CheckSuiteID > b.CheckSuiteID
}

// verdictOf judges the newest run of each check and the newest state of each
// commit status on one head. Cancelled, skipped and neutral are not failures:
// a superseded push cancels its runs.
func verdictOf(inv reviewprovider.CIResultInventory, workflows map[int64]reviewprovider.ActionsHeadRun) branchVerdict {
	type run struct {
		at       time.Time
		workflow reviewprovider.ActionsHeadRun
		id       int64
		fail     bool
		done     bool
	}
	type identity struct {
		name            string
		workflow, suite int64
		status          bool
	}
	newest := map[identity]run{}
	keep := func(key identity, r run) {
		old, ok := newest[key]
		newer := !ok
		if ok {
			if key.status {
				newer = r.at.After(old.at) || r.at.Equal(old.at) && r.id > old.id
			} else if newerBranchRun(r.workflow, old.workflow) {
				newer = true
			} else if !newerBranchRun(old.workflow, r.workflow) {
				newer = r.id > old.id
			}
		}
		if newer {
			newest[key] = r
		}
	}
	// Check results and Actions runs are separate reads. A queued current
	// attempt must keep its warning even when the check inventory is older.
	latestWorkflow := map[int64]reviewprovider.ActionsHeadRun{}
	pending := false
	for _, workflow := range workflows {
		if workflow.WorkflowID <= 0 {
			pending = pending || workflow.Status != "" && workflow.Status != "completed"
			continue
		}
		if prior, ok := latestWorkflow[workflow.WorkflowID]; !ok || newerBranchRun(workflow, prior) {
			latestWorkflow[workflow.WorkflowID] = workflow
		}
	}
	for _, workflow := range latestWorkflow {
		pending = pending || workflow.Status != "" && workflow.Status != "completed"
	}
	for _, c := range inv.Checks {
		workflow := workflows[c.SuiteID]
		key := identity{name: c.Name, workflow: workflow.WorkflowID}
		if key.workflow <= 0 {
			key.suite = c.SuiteID
		}
		fail := c.Conclusion == "failure" || c.Conclusion == "timed_out" || c.Conclusion == "startup_failure" || c.Conclusion == "action_required"
		keep(key, run{workflow: workflow, id: c.ID, fail: fail, done: c.Status == "completed"})
	}
	for _, s := range inv.Statuses {
		keep(identity{name: s.Context, status: true}, run{at: s.UpdatedAt, id: s.ID, fail: s.State == "failure" || s.State == "error", done: s.State != "pending"})
	}
	names := map[string]int{}
	for key := range newest {
		names[key.name]++
	}
	v := branchVerdict{pending: pending}
	for key, r := range newest {
		v.checks++
		if !r.done {
			v.pending = true
			continue
		}
		if r.fail {
			name := key.name
			// Keep the familiar short label unless two identities share it.
			if names[name] > 1 {
				switch {
				case key.status:
					name += " (commit status)"
				case key.workflow > 0:
					name = fmt.Sprintf("%s (workflow %d)", name, key.workflow)
				default:
					name = fmt.Sprintf("%s (check suite %d)", name, key.suite)
				}
			}
			v.failed = append(v.failed, name)
		}
	}
	sort.Strings(v.failed)
	return v
}

func branchSubject(project, branch string) string { return project + " " + branch }

func branchHealthSubject(subject string) string {
	if len(subject) <= 160 {
		return subject
	}
	return fmt.Sprintf("%s:%x", short(subject, 90), sha256.Sum256([]byte(subject)))
}

// branchStatePrefix keys each watched branch's persisted state in metadata,
// so a restart (every deploy) keeps the last green head and the failure set
// the operators were last told about.
const branchStatePrefix = "instance_health:branch_ci:"

// branchState is one watched branch's last head seen green and the failed
// checks of its current red streak (empty while not red).
type branchState struct {
	Green  string   `json:"green,omitempty"`
	Failed []string `json:"failed,omitempty"`
}

// branchCI reads every watched branch head and returns the branch_ci_failed
// finding. A branch that cannot be read or is still running keeps its issue
// as it is; only a finished green head or a branch no longer watched clears it.
func (m *Monitor) branchCI(ctx context.Context) finding {
	f := finding{kind: branchCIKind, keep: map[string]bool{}}
	var watches []core.ProjectBranchWatch
	states, stored := map[string]branchState{}, map[string]string{}
	redHeads := map[string]string{}
	if err := func() error {
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		tx, err := m.store.DB().BeginTx(readCtx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer tx.Rollback()
		ctx := readCtx
		if watches, err = core.AllWatchedBranches(ctx, tx); err != nil {
			return err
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
	}(); err != nil {
		m.config.Report(err)
		return f
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	readers := map[string]BranchCIReader{}
	for _, target := range m.branchWatchOrder(watches) {
		w, branch := target.watch, target.branch
		subject := branchSubject(w.ProjectID, branch)
		if ctx.Err() != nil {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		reader, found := readers[w.ProjectID]
		if !found {
			reader = m.config.BranchCI(ctx, w.ProjectID)
			readers[w.ProjectID] = reader
		}
		if reader == nil {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		head, err := reader.BranchHead(ctx, w.Repository, branch)
		if err != nil || len(head) != 40 {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		inv, err := reader.CIResults(ctx, w.Repository, head)
		if err != nil || inv.HeadSHA != head || !strings.EqualFold(inv.Repository, w.Repository) {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		var workflows map[int64]reviewprovider.ActionsHeadRun
		if len(inv.Checks)+len(inv.Statuses) > 0 {
			// Qualify both red and green results using only this branch’s push runs.
			runs, err := reader.ActionsRunsForHead(ctx, w.Repository, w.RepositoryID, head)
			if err != nil {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			if runs.RepositoryID != w.RepositoryID || !strings.EqualFold(runs.Repository, w.Repository) || runs.HeadSHA != head {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			var bound bool
			inv, workflows, bound = ownChecks(inv, runs, branch)
			if !bound {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
		}
		if latest, err := reader.BranchHead(ctx, w.Repository, branch); err != nil || latest != head {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		v := verdictOf(inv, workflows)
		state := states[subject]
		switch {
		case len(v.failed) > 0:
			// A new failure set while already red is a new break: tell
			// the operators again (7e26126 then a474836, 12 Dec 2026).
			state.Failed = v.failed
			redHeads[subject] = head
			f.problems = append(f.problems, observation{kind: branchCIKind, subject: branchHealthSubject(subject), severity: "warning", escalate: branchCIEscalate, detail: branchDetail(w, branch, head, state.Green, v.failed)})
		case v.pending || v.checks == 0:
			f.keep[branchHealthSubject(subject)] = true
		default:
			state = branchState{Green: head}
		}
		states[subject] = state
	}
	f.branches = &branchFindings{watches, states, stored, redHeads}
	f.ok = true
	return f
}

type branchWatchTarget struct {
	watch  core.ProjectBranchWatch
	branch string
}

func (m *Monitor) branchWatchOrder(watches []core.ProjectBranchWatch) []branchWatchTarget {
	var targets []branchWatchTarget
	for _, watch := range watches {
		for _, branch := range watch.Branches {
			targets = append(targets, branchWatchTarget{watch, branch})
		}
	}
	if len(targets) > 0 {
		m.mu.Lock()
		start := int(m.branchNext % uint64(len(targets)))
		m.branchNext++
		m.mu.Unlock()
		return append(append(make([]branchWatchTarget, 0, len(targets)), targets[start:]...), targets[:start]...)
	}
	return targets
}

type branchFindings struct {
	watches          []core.ProjectBranchWatch
	states           map[string]branchState
	stored, redHeads map[string]string
}

// reconcileBranchStates commits the failure-set transition, the contact
// notice and the operator alert under the same health reconciliation.
func reconcileBranchStates(ctx context.Context, tx *sql.Tx, ops operators, f *finding, isolated *[]error) error {
	observed := f.branches
	watches, states, stored, redHeads := observed.watches, observed.states, observed.stored, observed.redHeads
	watched := map[string]bool{}
	for _, w := range watches {
		for _, branch := range w.Branches {
			watched[branchSubject(w.ProjectID, branch)] = true
		}
	}
	upsert, drop := map[string]string{}, []string{}
	for subject, state := range states {
		if !watched[subject] {
			continue
		}
		raw, err := json.Marshal(state)
		if err != nil {
			return err
		}
		if stored[subject] != string(raw) {
			upsert[subject] = string(raw)
		}
	}
	for subject := range stored {
		if !watched[subject] {
			drop = append(drop, subject)
		}
	}
	currentWatches, err := core.AllWatchedBranches(ctx, tx)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(watches, currentWatches, func(a, b core.ProjectBranchWatch) bool {
		return a.ProjectID == b.ProjectID && a.RepositoryID == b.RepositoryID && a.Repository == b.Repository && slices.Equal(a.Branches, b.Branches)
	}) {
		f.ok = false
		return nil
	}
	if len(upsert) == 0 && len(drop) == 0 {
		return nil
	}
	current := map[string]bool{}
	for _, watch := range currentWatches {
		for _, branch := range watch.Branches {
			current[branchSubject(watch.ProjectID, branch)] = true
		}
	}
	byProject := map[string][]string{}
	for subject := range upsert {
		project, _, _ := strings.Cut(subject, " ")
		byProject[project] = append(byProject[project], subject)
	}
	for project, subjects := range byProject {
		if _, err := tx.ExecContext(ctx, "SAVEPOINT branch_contact_project"); err != nil {
			return err
		}
		err := persistBranchProject(ctx, tx, ops, project, subjects, current, upsert, stored, redHeads, states)
		if err != nil {
			var contactErr branchContactError
			if !errors.As(err, &contactErr) || ctx.Err() != nil {
				return err
			}
			if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO branch_contact_project"); rollbackErr != nil {
				return errors.Join(err, rollbackErr)
			}
			*isolated = append(*isolated, fmt.Errorf("branch CI contact project %s: %w", project, contactErr.error))
			// Keep the failed project's previous alerts unchanged. The next
			// pass must re-observe this project before attempting publication.
			for subject := range current {
				if owner, _, _ := strings.Cut(subject, " "); owner == project {
					f.keep[branchHealthSubject(subject)] = true
				}
			}
			f.problems = slices.DeleteFunc(f.problems, func(p observation) bool { return f.keep[p.subject] })
		}
		if _, err := tx.ExecContext(ctx, "RELEASE branch_contact_project"); err != nil {
			return err
		}
	}
	for _, subject := range drop {
		if current[subject] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=? AND value=?`, branchStatePrefix+subject, stored[subject]); err != nil {
			return err
		}
	}
	return nil
}

type branchContactError struct{ error }

func persistBranchProject(ctx context.Context, tx *sql.Tx, ops operators, project string, subjects []string, current map[string]bool, upsert, stored, redHeads map[string]string, states map[string]branchState) error {
	for _, subject := range subjects {
		_, branch, _ := strings.Cut(subject, " ")
		value := upsert[subject]
		if !current[subject] {
			continue
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value)
 SELECT ?,? WHERE ?='' OR EXISTS(SELECT 1 FROM metadata WHERE key=?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE metadata.value=?`,
			branchStatePrefix+subject, value, stored[subject], branchStatePrefix+subject, stored[subject])
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			continue
		}
		var before branchState
		_ = json.Unmarshal([]byte(stored[subject]), &before)
		failed := states[subject].Failed
		if slices.Equal(before.Failed, failed) {
			continue
		}
		if len(failed) == 0 {
			continue
		}
		worker, err := inbox.ContactFeedRecipient(ctx, tx, project)
		if err != nil {
			return branchContactError{err}
		}
		if worker == "" {
			continue
		}
		// Leave the opening transition to the independently retried operator
		// notice when this contact will receive that opening. An existing notice
		// never covers a changed failure set.
		if len(before.Failed) == 0 && project == ops.home && slices.Contains(ops.workers, worker) {
			var openingCovered bool
			if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS(
    SELECT 1 FROM instance_health_issues
    WHERE kind=? AND subject=? AND report_identity='' AND state='open' AND notified_at<>''
   )`, branchCIKind, branchHealthSubject(subject)).Scan(&openingCovered); err != nil {
				return err
			}
			if openingCovered {
				continue
			}
		}
		scope := core.Scope{ProjectID: project, PrincipalID: servicePrincipal}
		// Keep this cursor across recovery and unwatching. The notice and
		// cursor share the branch transition's rollback and commit.
		var revision string
		if err := tx.QueryRowContext(ctx, `INSERT INTO metadata(key,value) VALUES(?, '1')
 ON CONFLICT(key) DO UPDATE SET value=CAST(value AS INTEGER)+1
 WHERE CAST(value AS INTEGER)<9223372036854775807 RETURNING value`,
			"instance_health:branch_contact_notice:"+subject).Scan(&revision); err != nil {
			return branchContactError{err}
		}
		if err := inbox.PublishContactRed(ctx, tx, scope, worker, branch, redHeads[subject], "revision:"+revision, failed); err != nil {
			return branchContactError{err}
		}
	}
	return nil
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
	case len(green) == 40 && green != head:
		detail += fmt.Sprintf(" Last green %s; the break is in https://github.com/%s/compare/%s...%s .", green[:12], w.Repository, green[:12], head[:12])
	case green == "":
		detail += " FireController has not seen this branch green yet, so it cannot name the commit range of the break."
	}
	return detail + " Every PR based on this branch inherits the break; fix the branch first."
}
