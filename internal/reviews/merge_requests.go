package reviews

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	mergeRecordPrefix = "reviews:merge_requests:"

	// MergeRecheckLimit ends the Rechecking label, and the gate's extra passes,
	// for a recheck that turned into a longer wait such as a new CI run.
	MergeRecheckLimit = 10 * time.Minute
	// droppedMergeShown is how long the row keeps saying why a merge was dropped.
	droppedMergeShown = 24 * time.Hour

	MergeWaiting = "waiting"
	MergeDropped = "dropped"
)

// MergeRequest is a Merge press that FireController holds until the merge gate
// passes again, or the reason it was dropped.
type MergeRequest struct {
	State       string `json:"state"`
	Message     string `json:"message,omitempty"`
	RequestedAt string `json:"requested_at"`
	ExpiresAt   string `json:"expires_at"`
}

// StoredMergeRequest also holds who asked, whose access is checked again before
// the merge, and the exact head and base branch they asked for.
type StoredMergeRequest struct {
	ID          string    `json:"id"`
	Head        string    `json:"head"`
	Base        string    `json:"base"`
	State       string    `json:"state"`
	Message     string    `json:"message,omitempty"`
	RequestedAt time.Time `json:"requested_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	SettledAt   time.Time `json:"settled_at,omitzero"`
	Actor       string    `json:"actor"`
	Worker      string    `json:"worker,omitempty"`
	Credential  string    `json:"credential"`
}

// MergeRecheck is a PR whose merge gate approval was withdrawn, with nothing
// wrong found, and is being proved again.
type MergeRecheck struct {
	Head  string    `json:"head"`
	Base  string    `json:"base"`
	Since time.Time `json:"since"`
}

// MergeRecord is one project's waiting merges and rechecks by PR number, kept
// in the metadata table so a waiting merge survives a restart.
type MergeRecord struct {
	Rechecking map[int64]MergeRecheck       `json:"rechecking,omitempty"`
	Requests   map[int64]StoredMergeRequest `json:"requests,omitempty"`
}

func ReadMergeRecord(ctx context.Context, tx *sql.Tx, project string) (MergeRecord, error) {
	record := MergeRecord{}
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, mergeRecordPrefix+project).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return MergeRecord{}, err
	}
	// Unreadable, it reads as nothing waiting: no merge happens by itself.
	if raw != "" && json.Unmarshal([]byte(raw), &record) != nil {
		record = MergeRecord{}
	}
	if record.Rechecking == nil {
		record.Rechecking = map[int64]MergeRecheck{}
	}
	if record.Requests == nil {
		record.Requests = map[int64]StoredMergeRequest{}
	}
	return record, nil
}

// ChangeMergeRecord edits the project's record in the caller's transaction and
// tells open pages when it changed.
func ChangeMergeRecord(ctx context.Context, tx *sql.Tx, scope core.Scope, now time.Time, edit func(*MergeRecord)) error {
	record, err := ReadMergeRecord(ctx, tx, scope.ProjectID)
	if err != nil {
		return err
	}
	before, err := json.Marshal(record)
	if err != nil {
		return err
	}
	edit(&record)
	for number, request := range record.Requests {
		if request.State == MergeDropped && now.Sub(request.SettledAt) >= droppedMergeShown {
			delete(record.Requests, number)
		}
	}
	after, err := json.Marshal(record)
	if err != nil || string(after) == string(before) {
		return err
	}
	if len(record.Requests) == 0 && len(record.Rechecking) == 0 {
		_, err = tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=?`, mergeRecordPrefix+scope.ProjectID)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, mergeRecordPrefix+scope.ProjectID, string(after))
	}
	if err != nil {
		return err
	}
	return core.AppendEvent(ctx, tx, scope, "review.merge_updated", scope.ProjectID, 1, struct{}{})
}

// attachMergeRecord adds the waiting merge and the recheck to the PRs being
// read, for mergeStatus to show.
func attachMergeRecord(ctx context.Context, tx *sql.Tx, project string, items []PullSummary) error {
	record, err := ReadMergeRecord(ctx, tx, project)
	if err != nil {
		return err
	}
	now := time.Now()
	for i := range items {
		p := &items[i]
		if p.State != "open" {
			continue
		}
		check, found := record.Rechecking[p.Number]
		p.mergeRechecking = found && check.Head == p.HeadSHA && check.Base == p.BaseRef && now.Sub(check.Since) < MergeRecheckLimit
		r, found := record.Requests[p.Number]
		if !found {
			continue
		}
		// A dropped request explains a change. Only a waiting request
		// still applies to the exact head and branch originally selected.
		if r.State == MergeWaiting && r.Head == p.HeadSHA && r.Base == p.BaseRef ||
			r.State == MergeDropped && now.Sub(r.SettledAt) < droppedMergeShown {
			p.mergeRequest = &MergeRequest{State: r.State, Message: r.Message,
				RequestedAt: r.RequestedAt.UTC().Format(time.RFC3339), ExpiresAt: r.ExpiresAt.UTC().Format(time.RFC3339)}
		}
	}
	return nil
}
