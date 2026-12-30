package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const walkFailurePrefix = "review-walk-failure:"

// walkFailure is one lane's current run of failed automatic walks, kept in the
// metadata table. A walk that reaches a verdict removes it, and so does planning
// when nothing in the lane waits for a review.
type walkFailure struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
	Last   time.Time `json:"last"`
	// Persists is set once the failure outlasted the walk's own retries.
	Persists bool `json:"persists"`
	// Basis is the lane's basis revision. Turning the lane off or on again
	// changes it, which ends the run.
	Basis int64 `json:"basis"`
}

func walkFailureKey(project, channel string) string {
	return walkFailurePrefix + project + ":" + channel
}

func readWalkFailure(ctx context.Context, tx *sql.Tx, project, channel string) (walkFailure, error) {
	var raw string
	var f walkFailure
	err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, walkFailureKey(project, channel)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if json.Unmarshal([]byte(raw), &f) != nil {
		// Only delays and an alert depend on it. Unreadable, it reads as no
		// run of failures: no alert, and the next failed walk starts a fresh
		// run, which alerts once it outlasts its retries again.
		return walkFailure{}, nil
	}
	return f, nil
}

// recordWalkFailure starts, extends or ends the lane's run of failures after an
// automatic walk ended. An interrupted walk says nothing about it.
func (e *Engine) recordWalkFailure(ctx context.Context, tx *sql.Tx, id, project string, basis int64) error {
	r, err := readRun(ctx, tx, project, id)
	if err != nil {
		return err
	}
	key := walkFailureKey(project, r.Channel)
	switch walkEnding(r.State, r.Reason) {
	case walkInterrupted:
		return nil
	case walkJudged:
		_, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=?`, key)
		return err
	}
	f, err := readWalkFailure(ctx, tx, project, r.Channel)
	if err != nil {
		return err
	}
	now := e.sampleExecutionTime().UTC()
	if f.Since.IsZero() || f.Basis != basis {
		f = walkFailure{Since: now, Basis: basis}
	}
	f.Reason, f.Last = r.Reason, now
	f.Persists = f.Persists || !transientAutomaticSourceHold(r) && now.Sub(f.Since) >= walkFailedDelay
	_, err = tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, encoded(f))
	return err
}

// clearIdleWalkFailure ends the lane's run of failures once the stored state
// proves that the lane has no work left.
func (e *Engine) clearIdleWalkFailure(ctx context.Context, project, channel string) error {
	key, seen := walkFailureKey(project, channel), ""
	if err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		seen = ""
		var raw string
		err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		idle, err := laneIdle(ctx, tx, project, channel)
		if automaticProjectRefused(err) {
			return nil // Damaged state proves nothing.
		}
		if idle {
			seen = raw
		}
		return err
	}); err != nil || seen == "" {
		return err
	}
	return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=? AND value=?`, key, seen)
		return err
	})
}

// laneIdle reports whether the lane cannot start a review at all (its project's
// reviews are paused or the channel was removed), or no review is under way in
// it and every queued PR is closed, merged, a Draft, paused or finished with its
// rounds there. A pause wins over a queued review, which cannot start either.
// A PR whose state is not stored, or that only waits for something, is still work.
func laneIdle(ctx context.Context, tx *sql.Tx, project, channel string) (bool, error) {
	c, _, err := readConfiguration(ctx, tx, project)
	if err != nil {
		return false, err
	}
	if c.Paused || !slices.Contains(c.Channels, channel) {
		return true, nil
	}
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations WHERE project_id=? AND channel=? AND state IN ('queued','preparing','posting','active','uncertain'))`, project, channel).Scan(&busy); err != nil || busy {
		return false, err
	}
	facts, err := readTurnFacts(ctx, tx, project, c.Queue)
	if err != nil {
		return false, err
	}
	for _, number := range c.Queue {
		f := facts[number]
		if f.State == "closed" || f.State == "merged" || f.Draft != nil && *f.Draft {
			continue
		}
		control, err := readPullScheduling(ctx, tx, project, number)
		if err != nil {
			return false, err
		}
		if control.Paused {
			continue
		}
		rounds, err := readRoundControl(ctx, tx, project, number, channel)
		if err != nil {
			return false, err
		}
		if !rounds.Configured || !rounds.Closed && !roundDone(rounds) {
			return false, nil
		}
	}
	return true, nil
}

const sourceLimitPrefix = "github-read-limit:"

// sourceReadGroup names the GitHub login a capability reads with. An engine
// without installed logins treats each capability as its own.
func (e *Engine) sourceReadGroup(capability string) string {
	if group := e.sourceReadGroups[capability]; group != "" {
		return group
	}
	return "capability:" + capability
}

// recordSourceLimit keeps the latest retry time GitHub proved for a login while
// a queue was walked. It belongs to the login, not to the walk or its verdict.
func (e *Engine) recordSourceLimit(ctx context.Context, capability string, until time.Time) error {
	return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		stored, err := e.sourceLimitedUntil(ctx, tx, capability)
		if err != nil || !until.After(stored) {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
			sourceLimitPrefix+e.sourceReadGroup(capability), until.UTC().Format(time.RFC3339Nano))
		return err
	})
}

func (e *Engine) sourceLimitedUntil(ctx context.Context, q EvidenceQuery, capability string) (time.Time, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, sourceLimitPrefix+e.sourceReadGroup(capability)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	until, valid := attemptRecordedTime(raw)
	if !valid {
		return time.Time{}, nil
	}
	return until, nil
}

// sourceRetryNotBefore returns the retry time GitHub proved, or the zero time.
func sourceRetryNotBefore(err error) time.Time {
	var limited *reviewprovider.Error
	if errors.As(err, &limited) && limited.Code == "provider_rate_limited" && limited.RetryTiming.State == "proven" {
		return limited.RetryTiming.NotBefore
	}
	return time.Time{}
}

// FailingLane is an automatic review lane whose queue checks keep failing, so
// that no review can start there.
type FailingLane struct {
	ProjectID, ProjectName, Channel, Reason string
	Since, Last                             time.Time
}

// FailingLanes lists the lanes that need somebody to act. A lane stays
// listed when its checks stop, until one works or nothing there needs a review.
func FailingLanes(ctx context.Context, tx *sql.Tx) ([]FailingLane, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.id,p.name,l.channel FROM review_scheduling s
 JOIN projects p ON p.id=s.project_id
 JOIN (SELECT 'cli' AS channel UNION ALL SELECT 'hosted') l ON CASE l.channel WHEN 'cli' THEN s.automatic_cli ELSE s.automatic_hosted END=1
 WHERE EXISTS(SELECT 1 FROM metadata WHERE key=?||p.id||':'||l.channel)
 AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id)
 ORDER BY p.id,l.channel`, walkFailurePrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lanes []FailingLane
	for rows.Next() {
		var l FailingLane
		if err := rows.Scan(&l.ProjectID, &l.ProjectName, &l.Channel); err != nil {
			return nil, err
		}
		lanes = append(lanes, l)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	failing := lanes[:0]
	for _, l := range lanes {
		f, err := readWalkFailure(ctx, tx, l.ProjectID, l.Channel)
		if err != nil {
			return nil, err
		}
		if !f.Persists {
			continue
		}
		basis, err := automaticChannelBasisRevision(ctx, tx, l.ProjectID, l.Channel)
		if err != nil && !automaticProjectRefused(err) {
			return nil, err
		}
		// One project's damaged settings must not hide its lane or stop the rest.
		if err != nil || f.Basis == basis {
			l.Reason, l.Since, l.Last = f.Reason, f.Since, f.Last
			failing = append(failing, l)
		}
	}
	return failing, nil
}
