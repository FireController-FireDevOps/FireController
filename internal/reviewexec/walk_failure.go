package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const walkFailurePrefix = "review-walk-failure:"

// walkFailureQuiet ends a run of failures: walks follow each other within 30
// minutes, so a longer gap means that nothing was waiting for a review.
const walkFailureQuiet = 2 * time.Hour

// walkFailure is one lane's current run of failed automatic walks, kept in the
// metadata table. Any walk that reaches a verdict removes it.
type walkFailure struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
	Last   time.Time `json:"last"`
	// Persists is set once the failure outlasted the walk's own retries.
	Persists bool `json:"persists"`
	// NotBefore is GitHub's latest proven retry time for this capability.
	NotBefore  time.Time `json:"not_before"`
	Capability string    `json:"capability"`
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
		return walkFailure{}, nil // Only delays and an alert depend on it.
	}
	return f, nil
}

// recordWalkFailure starts, extends or ends the lane's run of failures after an
// automatic walk ended. An interrupted walk says nothing about it.
func (e *Engine) recordWalkFailure(ctx context.Context, tx *sql.Tx, id, project string, notBefore time.Time) error {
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
	if f.Since.IsZero() || now.Sub(f.Last) > walkFailureQuiet {
		f.Since, f.Persists = now, false
	}
	if f.Capability != r.CapabilityFingerprint {
		f.Capability, f.NotBefore = r.CapabilityFingerprint, time.Time{}
	}
	if notBefore.After(f.NotBefore) {
		f.NotBefore = notBefore.UTC()
	}
	f.Reason, f.Last = r.Reason, now
	f.Persists = f.Persists || !transientAutomaticSourceHold(r) && now.Sub(f.Since) >= walkFailedDelay
	_, err = tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, encoded(f))
	return err
}

// walkLimited reports whether GitHub's retry time for a walk in either lane of
// the project is still ahead: both lanes read with the same login.
func walkLimited(ctx context.Context, tx *sql.Tx, project, capability string, now time.Time) (bool, error) {
	for _, channel := range []string{"hosted", "cli"} {
		f, err := readWalkFailure(ctx, tx, project, channel)
		if err != nil {
			return false, err
		}
		if f.Capability == capability && now.Before(f.NotBefore) {
			return true, nil
		}
	}
	return false, nil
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
	Since                                   time.Time
}

// FailingLanes lists the lanes that need somebody to act. A lane whose
// automatic scheduling is off, or that stopped being checked, is left out.
func FailingLanes(ctx context.Context, tx *sql.Tx, now time.Time) ([]FailingLane, error) {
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
		if f.Persists && now.Sub(f.Last) <= walkFailureQuiet {
			l.Reason, l.Since = f.Reason, f.Since
			failing = append(failing, l)
		}
	}
	return failing, nil
}
