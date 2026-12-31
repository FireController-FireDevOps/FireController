package reviewexec

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/githubhook"
)

type lifecycleHint struct {
	wanted, done uint64
	attemptAt    time.Time
	head         string
}

const maxPendingWebhookTargets = 6400

func hasPendingLifecycleHint(due lifecycleDue) bool {
	return due.hints[lifecycleMetadata].wanted > due.hints[lifecycleMetadata].done ||
		due.hints[lifecycleEnrichment].wanted > due.hints[lifecycleEnrichment].done
}

// webhookHintSlots bounds concurrent webhook hint reads, so a burst of CI
// deliveries can't take every database reader.
var webhookHintSlots = make(chan struct{}, 2)

// HintGitHub queues acquisition, never provider facts. Only already enrolled,
// visible PRs in the asserted stable repository can receive these local hints.
func (e *Engine) HintGitHub(ctx context.Context, hint githubhook.Hint) error {
	if ctx == nil || e == nil || e.store == nil {
		return invalid()
	}
	if hint.RepositoryID <= 0 || !hint.Metadata && !hint.CI || len(hint.PullNumbers) > 100 || hint.HeadSHA != "" && !sha.MatchString(hint.HeadSHA) {
		return nil
	}
	// Waiting here holds no reader. A hint that gets no slot before its request
	// ends is dropped, and ordinary polling still covers it.
	select {
	case webhookHintSlots <- struct{}{}:
		defer func() { <-webhookHintSlots }()
	case <-ctx.Done():
		return lifecycleHintUnavailable()
	}
	e.lifecycleMu.RLock()
	watchSchedule := e.lifecycleSchedule
	e.lifecycleMu.RUnlock()
	type match struct {
		key          lifecycleKey
		metadata, ci bool
		head         string
		capability   string
	}
	var matches []match
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT p.id,c.body_json FROM projects p JOIN review_execution_config c ON c.project_id=p.id AND c.revision=(SELECT MAX(current.revision) FROM review_execution_config current WHERE current.project_id=p.id) WHERE p.github_repository_id=? ORDER BY p.id LIMIT 65`, hint.RepositoryID)
		if err != nil {
			return err
		}
		type project struct {
			id string
			c  Configuration
		}
		var projects []project
		for rows.Next() {
			var p project
			var body string
			if err = rows.Scan(&p.id, &body); err != nil {
				rows.Close()
				return err
			}
			p.c, err = decodeLifecycleConfiguration(ctx, tx, p.id, body)
			if len(projects) == 64 || err != nil {
				rows.Close()
				return lifecycleHintUnavailable()
			}
			projects = append(projects, p)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, p := range projects {
			if len(p.c.Queue) == 0 {
				continue
			}
			// CROSS JOIN keeps the short queue as the outer loop. SQLite otherwise
			// may start from every membership the project ever had.
			rows, err := tx.QueryContext(ctx, `SELECT p.number,v.head_sha,v.base_sha,v.base_ref
 FROM json_each(?2) ordered
 CROSS JOIN review_current_pulls p ON (p.project_id,p.number)=(?1,ordered.value)
 CROSS JOIN review_pull_memberships m ON (m.project_id,m.number,m.start_revision,m.position)=(p.project_id,p.number,p.start_revision,p.position)
 CROSS JOIN review_pull_versions v ON (v.project_id,v.number,v.version_revision)=(m.project_id,m.number,m.version_revision)
 WHERE NOT EXISTS(SELECT 1 FROM review_current_retired r WHERE (r.project_id,r.number)=(p.project_id,p.number))
 ORDER BY ordered.key`, p.id, encoded(p.c.Queue))
			if err != nil {
				return err
			}
			for rows.Next() {
				var number int64
				var head, baseSHA, base string
				if err = rows.Scan(&number, &head, &baseSHA, &base); err != nil {
					rows.Close()
					return err
				}
				sameHead := hint.HeadSHA != "" && hint.HeadSHA == head
				knownCI := false
				if watchSchedule != nil && hint.HeadSHA != "" {
					watchSchedule.mu.Lock()
					due := watchSchedule.due[lifecycleKey{p.id, number}]
					knownCI = due.ciHead == head && due.ciBaseSHA == baseSHA && due.ciBaseRef == base && due.ciCommit == hint.HeadSHA
					watchSchedule.mu.Unlock()
				}
				basePush := hint.BranchRef != "" && hint.BranchRef == base
				metadata := hint.Metadata && (slices.Contains(hint.PullNumbers, number) || sameHead || basePush)
				// A CI-only event cannot use its explicit PR number to refresh
				// a different head. A base push concerns that PR's current merge.
				ci := hint.CI && (sameHead || knownCI || basePush)
				if metadata || ci {
					if len(matches) >= maxPendingWebhookTargets {
						rows.Close()
						return lifecycleHintUnavailable()
					}
					matches = append(matches, match{lifecycleKey{p.id, number}, metadata, ci, head, p.c.CapabilityID})
				}
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return lifecycleHintUnavailable()
	}
	if hint.CI && hint.CompletedRunID > 0 {
		e.actionsRunWaits.wake(actionsRunKey{hint.RepositoryID, hint.CompletedRunID})
	}
	e.lifecycleMu.RLock()
	defer e.lifecycleMu.RUnlock()
	s := e.lifecycleSchedule
	if s == nil || !e.lifecycleRunning.Load() {
		if len(matches) == 0 {
			return nil
		}
		return lifecycleHintUnavailable()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	extra := 0
	for _, match := range matches {
		if s.readers[match.capability] == nil {
			return lifecycleHintUnavailable()
		}
		if !hasPendingLifecycleHint(s.due[match.key]) {
			extra++
		}
	}
	// Periodic observation state does not consume the pending webhook budget.
	if extra > 0 && len(s.due)+extra > maxPendingWebhookTargets {
		for _, due := range s.due {
			if hasPendingLifecycleHint(due) {
				extra++
				if extra > maxPendingWebhookTargets {
					return lifecycleHintUnavailable()
				}
			}
		}
	}
	// Admission is complete. Mutate both kinds of demand under one lock,
	// including watches of PRs that are not enrolled in the lifecycle queue.
	s.hintCIWatchesLocked(hint)
	for _, match := range matches {
		due := s.due[match.key]
		if match.metadata {
			due.hints[lifecycleMetadata].wanted++
		}
		if match.ci {
			due.hints[lifecycleEnrichment].wanted++
			due.hints[lifecycleEnrichment].head = match.head
		}
		s.due[match.key] = due
	}
	return nil
}

func lifecycleHintUnavailable() error {
	return core.Fail("overloaded", "GitHub observation hints cannot currently be scheduled.", 503)
}
