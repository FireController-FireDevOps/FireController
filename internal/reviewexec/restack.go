package reviewexec

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Auto-restack: when a stacked PR's parent moved or merged and its review is
// blocked on that, the controller merges the new base into the PR's branch
// and pushes with a lease. It never rebases (that drops merge-carried
// changes), never merges the PR and never pushes over commits it did not read. Conflicts go to the PR's owner through the PR's existing
// "review blocked" notice. See docs/review-source.md#auto-restack.

// RestackTarget is one PR whose review is held because its parent moved
// (parent_moved) or merged (parent_unavailable).
type RestackTarget struct {
	ProjectID    string
	RepositoryID int64
	PullNumber   int64
	Head         string
	Reason       string
	// BeforePush checks live admission after the restack is prepared.
	BeforePush func(context.Context) bool
}

// RestackOutcome reports what one attempt did. Outcome is pushed, conflict,
// busy (the owner pushed moments ago), disabled or skipped (nothing to do).
type RestackOutcome struct {
	Outcome    string
	Parent     int64
	NewBase    string
	NewHead    string
	Retargeted string
	Conflicts  []string
}

// Restacker attempts one restack with a capability's GitHub credential and
// review workspace.
type Restacker func(context.Context, RestackTarget) (RestackOutcome, error)

// RestackPermission checks, once per process and repository, whether a
// capability's credential may push there. The implementation reports a
// refusal as a controller fault itself.
type RestackPermission func(ctx context.Context, repositoryID int64) (bool, error)

// SetRestackPermission installs the push-permission check for one capability.
func (e *Engine) SetRestackPermission(capabilityID string, check RestackPermission) {
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	if e.restackPermissions == nil {
		e.restackPermissions = map[string]RestackPermission{}
	}
	e.restackPermissions[capabilityID] = check
}

// restackPushAllowed is the cached permission per capability and repository.
func (e *Engine) restackPushAllowed(ctx context.Context, capability string, repository int64, diagnostics io.Writer) bool {
	key := fmt.Sprintf("%s/%d", capability, repository)
	restacks.mu.Lock()
	if allowed, ok := restacks.push[key]; ok {
		restacks.mu.Unlock()
		return allowed
	}
	check := e.restackPermissions[capability]
	restacks.mu.Unlock()
	if check == nil {
		return true
	}
	allowed, err := check(ctx, repository)
	if err != nil {
		unreadDiagnostic(diagnostics, "Auto-restack could not read push permission for repository %d: %v", repository, err)
		return false
	}
	unreadDiagnostic(diagnostics, "Auto-restack push permission for repository %d (%s): push=%t.", repository, capability, allowed)
	restacks.mu.Lock()
	restacks.push[key] = allowed
	restacks.mu.Unlock()
	return allowed
}

// RestackPushStatus lists the checked push permissions, "capability/repository" to allowed.
func RestackPushStatus() map[string]bool {
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	out := make(map[string]bool, len(restacks.push))
	for k, v := range restacks.push {
		out[k] = v
	}
	return out
}

// SetRestacker installs the restacker for one capability.
func (e *Engine) SetRestacker(capabilityID string, r Restacker) {
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	if e.restackers == nil {
		e.restackers = map[string]Restacker{}
	}
	e.restackers[capabilityID] = r
}

type restackRecord struct {
	outcome RestackOutcome
	at      time.Time
	// failingSince is when consecutive failed attempts began.
	failingSince time.Time
}

// restacks remembers the latest attempt per PR head, for retry spacing and
// for the owner's notice. It is process memory: a restart simply retries.
var restacks = struct {
	mu   sync.Mutex
	last map[string]restackRecord
	push map[string]bool
}{last: map[string]restackRecord{}, push: map[string]bool{}}

func restackKey(project string, pull int64, head string) string {
	return fmt.Sprintf("%s#%d@%s", project, pull, head)
}

const (
	restackInterval   = 3 * time.Minute
	restackRetryAfter = 15 * time.Minute
	// restackConflictRetry spaces retries of a conflicting head: only a parent
	// that moved again can change the result.
	restackConflictRetry = time.Hour
	restackFailingFor    = time.Hour
	// restackQuiet leaves a head its owner pushed this recently alone.
	restackQuiet = 15 * time.Minute
)

// restackConflict returns the owner-facing text for a conflicting head or
// after a head has failed to restack for long enough to need the owner.
func restackConflict(project string, pull int64, head string, now time.Time) string {
	restacks.mu.Lock()
	record, ok := restacks.last[restackKey(project, pull, head)]
	restacks.mu.Unlock()
	if !ok {
		return ""
	}
	if record.outcome.Outcome == "failed" && now.Sub(record.failingSince) >= restackFailingFor {
		return "Review blocked: FireController could not restack this PR onto its parent (see the controller log). Rebase it onto its parent's current head and push."
	}
	if record.outcome.Outcome != "conflict" {
		return ""
	}
	base := record.outcome.NewBase
	if len(base) > 12 {
		base = base[:12]
	}
	return fmt.Sprintf("Review blocked by conflict: FireController tried to restack this PR onto %s and it conflicts in %s. Merge the parent in yourself, resolve the conflict and push; nothing was pushed for you.", base, strings.Join(record.outcome.Conflicts, ", "))
}

// RunRestacks checks for restacks on each tick until ctx ends. The first
// pass waits for a tick to keep provider reads out of the startup path.
func (e *Engine) RunRestacks(ctx context.Context, diagnostics io.Writer) {
	ticker := time.NewTicker(restackInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.restackPass(ctx, diagnostics)
			e.fullCIPass(ctx, diagnostics)
		}
	}
}

func autoRestackEnabled(ctx context.Context, tx *sql.Tx, project string) (bool, error) {
	setting, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.AutoRestack)
	return setting.Value == settingsmodel.On, err
}

func (e *Engine) reportRestackState(project string, enabled bool, diagnostics io.Writer) {
	restacks.mu.Lock()
	previous, seen := e.restackStates[project]
	if e.restackStates == nil {
		e.restackStates = make(map[string]bool)
	}
	e.restackStates[project] = enabled
	restacks.mu.Unlock()
	if !seen || previous != enabled {
		state := settingsmodel.Off
		if enabled {
			state = settingsmodel.On
		}
		unreadDiagnostic(diagnostics, "Auto-restack %s for project %s", state, project)
	}
}

func (e *Engine) restackStillEnabled(ctx context.Context, project string, diagnostics io.Writer) bool {
	var enabled bool
	err := readOnly(ctx, e.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
		var err error
		enabled, err = autoRestackEnabled(ctx, tx, project)
		return err
	})
	if err != nil && ctx.Err() == nil {
		unreadDiagnostic(diagnostics, "Auto-restack could not read the setting for project %s: %v", project, err)
	}
	e.reportRestackState(project, enabled && err == nil, diagnostics)
	return enabled && err == nil
}

func (e *Engine) restackPass(ctx context.Context, diagnostics io.Writer) {
	restacks.mu.Lock()
	installed := len(e.restackers) > 0
	restacks.mu.Unlock()
	if !installed {
		return
	}
	type candidate struct {
		target     RestackTarget
		capability string
	}
	type projectState struct {
		queue      []int64
		enabled    bool
		repository int64
		capability string
	}
	projects := make(map[string]projectState)
	var due []candidate
	var integrate []integrationCandidate
	now := time.Now()
	err := readOnly(ctx, e.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT p.id,p.github_repository_id FROM projects p
 WHERE EXISTS(SELECT 1 FROM review_execution_config c WHERE c.project_id=p.id)
 AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id)
 ORDER BY p.id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var project string
			var repository int64
			if err = rows.Scan(&project, &repository); err != nil {
				rows.Close()
				return err
			}
			projects[project] = projectState{repository: repository}
		}
		if err = rows.Close(); err != nil {
			return err
		}
		if err = rows.Err(); err != nil {
			return err
		}
		active := 0
		for project, state := range projects {
			enabled, err := autoRestackEnabled(ctx, tx, project)
			if err != nil {
				unreadDiagnostic(diagnostics, "Auto-restack could not read the setting for project %s: %v", project, err)
				continue
			}
			state.enabled = enabled
			if enabled {
				if config, _, err := readConfiguration(ctx, tx, project); err == nil && config.CapabilityID != "" {
					state.capability = config.CapabilityID
					state.queue = config.Queue
					active++
				}
			}
			projects[project] = state
		}
		if active == 0 {
			return nil
		}
		pulls, err := blockedPullsFor(ctx, tx, now.Add(-30*time.Minute), restackHolds, func(project string) bool {
			return projects[project].capability != ""
		})
		if err != nil {
			return err
		}
		for _, p := range pulls {
			state := projects[p.ProjectID]
			if state.capability == "" || !slices.Contains(restackHolds, p.Reason) {
				continue
			}
			restacks.mu.Lock()
			record, tried := restacks.last[restackKey(p.ProjectID, p.PullNumber, p.Head)]
			restacks.mu.Unlock()
			if tried && (record.outcome.Outcome == "conflict" && now.Sub(record.at) < restackConflictRetry ||
				record.outcome.Outcome != "busy" && now.Sub(record.at) < restackRetryAfter) {
				continue
			}
			busy, err := restackBusy(ctx, tx, p.ProjectID, p.PullNumber)
			if err != nil {
				return err
			}
			if busy {
				continue
			}
			due = append(due, candidate{RestackTarget{ProjectID: p.ProjectID, RepositoryID: state.repository, PullNumber: p.PullNumber, Head: p.Head, Reason: p.Reason}, state.capability})
		}
		for project, state := range projects {
			if state.capability == "" {
				continue
			}
			found, err := integrationCandidates(ctx, tx, project, state.repository, state.capability, state.queue, now)
			if err != nil {
				unreadDiagnostic(diagnostics, "Integration could not list candidates for project %s: %v", project, err)
				continue
			}
			integrate = append(integrate, found...)
		}
		return nil
	})
	if err != nil {
		unreadDiagnostic(diagnostics, "Auto-restack could not list candidates: %v", err)
		return
	}
	for project, state := range projects {
		e.reportRestackState(project, state.enabled, diagnostics)
		restacks.mu.Lock()
		installed := e.restackers[state.capability] != nil
		restacks.mu.Unlock()
		if installed && ctx.Err() == nil {
			checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			e.restackPushAllowed(checkCtx, state.capability, state.repository, diagnostics)
			cancel()
		}
	}
	for _, c := range due {
		restacks.mu.Lock()
		restacker := e.restackers[c.capability]
		restacks.mu.Unlock()
		if restacker == nil || ctx.Err() != nil || !e.restackPushAllowed(ctx, c.capability, c.target.RepositoryID, diagnostics) {
			continue
		}
		attemptCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		c.target.BeforePush = func(ctx context.Context) bool {
			return e.restackStillEnabled(ctx, c.target.ProjectID, diagnostics) && e.restackStillIdle(ctx, c.target, diagnostics)
		}
		outcome, err := restacker(attemptCtx, c.target)
		cancel()
		if outcome.Outcome == "disabled" ||
			(outcome.Outcome == "conflict" && !e.restackStillEnabled(ctx, c.target.ProjectID, diagnostics)) {
			continue
		}
		if err != nil {
			if outcome.Outcome == "pushed" && outcome.NewHead != c.target.Head {
				unreadDiagnostic(diagnostics, "Auto-restack pushed PR #%d (%s) as %s before the retarget failed.", c.target.PullNumber, c.target.ProjectID, outcome.NewHead)
			}
			unreadDiagnostic(diagnostics, "Auto-restack of PR #%d (%s) failed: %v", c.target.PullNumber, c.target.ProjectID, err)
			outcome = RestackOutcome{Outcome: "failed"}
		}
		restacks.mu.Lock()
		if len(restacks.last) > 4096 {
			clear(restacks.last)
		}
		key := restackKey(c.target.ProjectID, c.target.PullNumber, c.target.Head)
		previous, had := restacks.last[key]
		record := restackRecord{outcome: outcome, at: time.Now()}
		switch {
		case had && previous.outcome.Outcome == "conflict" && outcome.Outcome != "pushed" && outcome.Outcome != "conflict":
			// Keep the owner's conflict notice steady; only a new result replaces it.
			record = previous
			record.at = time.Now()
		case outcome.Outcome == "failed" && had && previous.outcome.Outcome == "failed":
			record.failingSince = previous.failingSince
		case outcome.Outcome == "failed":
			record.failingSince = record.at
		}
		restacks.last[key] = record
		restacks.mu.Unlock()
		switch outcome.Outcome {
		case "pushed":
			unreadDiagnostic(diagnostics, "Auto-restack pushed PR #%d (%s) onto %s as %s%s.", c.target.PullNumber, c.target.ProjectID, outcome.NewBase, outcome.NewHead, retargetNote(outcome))
		case "conflict":
			unreadDiagnostic(diagnostics, "Auto-restack of PR #%d (%s) conflicts in %s; left to its owner.", c.target.PullNumber, c.target.ProjectID, strings.Join(outcome.Conflicts, ", "))
		}
	}
	// Restacks first: a restacked head is integrated on the next pass.
	e.integrationPass(ctx, integrate, diagnostics)
}

// restackStillIdle repeats restackBusy right before a retarget or push: a
// review may have started since the pass listed this PR, and moving the PR
// would stop it. An unreadable answer also holds; the next pass tries again.
func (e *Engine) restackStillIdle(ctx context.Context, target RestackTarget, diagnostics io.Writer) bool {
	busy := true
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		busy, err = restackBusy(ctx, tx, target.ProjectID, target.PullNumber)
		return err
	})
	if err != nil {
		unreadDiagnostic(diagnostics, "Auto-restack could not check for a running review on PR #%d (%s): %v", target.PullNumber, target.ProjectID, err)
		return false
	}
	return !busy
}

func retargetNote(o RestackOutcome) string {
	if o.Retargeted == "" {
		return ""
	}
	return ", base retargeted to " + o.Retargeted
}

// restackHolds are the selection holds a restack can clear.
var restackHolds = []string{"parent_moved", "parent_unavailable"}

// restackBusy is true while an agent is working on the PR: a review is
// running on it, or accepted findings still wait for their fixes.
func restackBusy(ctx context.Context, tx *sql.Tx, project string, pull int64) (bool, error) {
	var running bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations WHERE project_id=? AND pull_number=? AND state IN ('preparing','posting','active','uncertain'))`, project, pull).Scan(&running); err != nil || running {
		return running, err
	}
	for _, channel := range []string{"hosted", "cli"} {
		pending, err := pendingReviewFixes(ctx, tx, project, pull, channel)
		if err != nil || pending {
			return pending, err
		}
	}
	return false, nil
}
