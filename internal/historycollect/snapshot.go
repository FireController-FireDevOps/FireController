// Package historycollect checks the records that the removed GitHub history
// collection left in the database. Nothing can add, change or read them any
// more; backups still verify them before a copy is trusted.
package historycollect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const (
	maxPage         = 2147483647
	maxCaptureBytes = (8 << 20) + 16384
)

var (
	digestPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	operationPattern = regexp.MustCompile(`^history_collection_[0-9a-f]{32}$`)
	pagePattern      = regexp.MustCompile(`^history_page_[0-9a-f]{32}$`)
)

type Selection struct {
	PullNumbers []int64 `json:"pull_numbers"`
}

// Position identifies one resource in a single uninterrupted acquisition pass.
// A durable owner must restart the unfinished resource on interrupted resume;
// old page numbers do not describe an immutable provider snapshot.
type Position struct {
	PullIndex int    `json:"pull_index"`
	Resource  string `json:"resource"`
	Page      int64  `json:"page"`
}

type Capture struct {
	Version        int             `json:"version"`
	RepositoryID   int64           `json:"repository_id"`
	RepositoryName string          `json:"repository_name"`
	PullNumber     int64           `json:"pull_number"`
	Resource       string          `json:"resource"`
	Page           int64           `json:"page"`
	CollectedAt    string          `json:"collected_at"`
	Count          int             `json:"count"`
	Facts          json.RawMessage `json:"facts"`
	Next           *Position       `json:"next,omitempty"`
}

type Operation struct {
	ID           string    `json:"id"`
	ProjectID    string    `json:"project_id"`
	RepositoryID int64     `json:"repository_id"`
	State        string    `json:"state"`
	Revision     int64     `json:"revision"`
	Reason       string    `json:"reason"`
	Selection    Selection `json:"selection"`
	Position     Position  `json:"position"`
	PassNumber   int64     `json:"pass_number"`
	PageCount    int64     `json:"page_count"`
	RecordCount  int64     `json:"record_count"`
	CreatedAt    string    `json:"created_at"`
	UpdatedAt    string    `json:"updated_at"`
}

type retainedOperation struct {
	Operation
	actor, worker, fingerprint string
}

type PageSummary struct {
	ID         string `json:"id"`
	Sequence   int64  `json:"sequence"`
	PassNumber int64  `json:"pass_number"`
	PullNumber int64  `json:"pull_number"`
	Resource   string `json:"resource"`
	Page       int64  `json:"page"`
	Count      int64  `json:"count"`
	SHA256     string `json:"sha256"`
	CreatedAt  string `json:"created_at"`
}

func storageError() error {
	return core.Fail("storage_unavailable", "Stored history collection is unavailable.", 500)
}

func validSelection(s Selection) bool {
	if len(s.PullNumbers) < 1 || len(s.PullNumbers) > 100 {
		return false
	}
	seen := make(map[int64]bool, len(s.PullNumbers))
	for _, n := range s.PullNumbers {
		if n < 1 || n > maxPage || seen[n] {
			return false
		}
		seen[n] = true
	}
	return true
}

func start() Position { return Position{Resource: "pull", Page: 1} }

func validPosition(s Selection, p Position) bool {
	if p.PullIndex < 0 || p.PullIndex >= len(s.PullNumbers) || p.Page < 1 || p.Page > maxPage {
		return false
	}
	switch p.Resource {
	case "pull":
		return p.Page == 1
	case "reviews", "review_comments", "issue_comments":
		return true
	default:
		return false
	}
}

func readOperation(ctx context.Context, tx *sql.Tx, project, id string) (retainedOperation, error) {
	var r retainedOperation
	var selection, position string
	err := tx.QueryRowContext(ctx, `SELECT id,project_id,repository_id,actor_id,worker_id,reader_fingerprint,selection_json,state,revision,reason,position_json,pass_number,page_count,record_count,created_at,updated_at FROM history_collections WHERE project_id=? AND id=?`, project, id).Scan(&r.ID, &r.ProjectID, &r.RepositoryID, &r.actor, &r.worker, &r.fingerprint, &selection, &r.State, &r.Revision, &r.Reason, &position, &r.PassNumber, &r.PageCount, &r.RecordCount, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, storageError()
	}
	if err != nil {
		return r, err
	}
	if len(selection) > 4096 || len(position) > 256 || strictjson.Decode([]byte(selection), &r.Selection) != nil || strictjson.Decode([]byte(position), &r.Position) != nil {
		return r, storageError()
	}
	if !validSelection(r.Selection) || !validPosition(r.Selection, r.Position) || r.Revision < 1 || r.PassNumber < 1 || r.PageCount < 0 || r.RecordCount < 0 || !digestPattern.MatchString(r.fingerprint) {
		return r, storageError()
	}
	switch r.State {
	case "queued", "running", "paused", "completed", "canceled":
	default:
		return r, storageError()
	}
	return r, nil
}

func validTime(value string) bool {
	t, err := time.Parse(time.RFC3339Nano, value)
	return err == nil && !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999 && len(value) <= 40
}

// validateCapture derives its position from selected source identity rather than
// trusting the retained continuation. It grants no external completeness claim.
func validateCapture(r retainedOperation, c Capture) (Position, []string, error) {
	p := Position{PullIndex: -1, Resource: c.Resource, Page: c.Page}
	for i, n := range r.Selection.PullNumbers {
		if n == c.PullNumber {
			p.PullIndex = i
			break
		}
	}
	if c.Version != 1 || c.RepositoryID != r.RepositoryID || c.RepositoryName == "" || !validTime(c.CollectedAt) || !validPosition(r.Selection, p) {
		return p, nil, storageError()
	}
	ids, err := reviewprovider.ValidateHistoryFacts(c.Resource, c.Facts)
	if err != nil || len(ids) != c.Count {
		return p, nil, storageError()
	}
	if c.Resource == "pull" {
		var pull reviewprovider.Pull
		if json.Unmarshal(c.Facts, &pull) != nil || pull.Number != c.PullNumber || pull.RepositoryID != c.RepositoryID {
			return p, nil, storageError()
		}
	}
	if c.Next != nil && c.Next.Resource == p.Resource && c.Next.PullIndex == p.PullIndex {
		if p.Resource == "pull" || p.Page == maxPage || c.Next.Page != p.Page+1 {
			return p, nil, storageError()
		}
		return p, ids, nil
	}
	next := p
	next.Page = 1
	switch p.Resource {
	case "pull":
		next.Resource = "reviews"
	case "reviews":
		next.Resource = "review_comments"
	case "review_comments":
		next.Resource = "issue_comments"
	case "issue_comments":
		next.Resource, next.PullIndex = "pull", next.PullIndex+1
	}
	if next.PullIndex == len(r.Selection.PullNumbers) {
		if c.Next != nil {
			return p, nil, storageError()
		}
	} else if c.Next == nil || *c.Next != next {
		return p, nil, storageError()
	}
	return p, ids, nil
}

// ValidateSnapshot validates all selected immutable acquisition facts and
// derived identity/checkpoint state during full read-only backup inspection.
// Ordinary reads remain bounded; this full graph check does no provider work.
func ValidateSnapshot(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,id FROM history_collections ORDER BY project_id,id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var project, id string
		if err := rows.Scan(&project, &id); err != nil {
			return err
		}
		r, err := readOperation(ctx, tx, project, id)
		if err != nil || !operationPattern.MatchString(id) || r.RepositoryID < 1 || r.actor == "" || r.worker == "" || !validTime(r.CreatedAt) || !validTime(r.UpdatedAt) {
			return storageError()
		}
		var repositoryID int64
		if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, project).Scan(&repositoryID); err != nil || repositoryID != r.RepositoryID {
			return storageError()
		}
		if r.State == "paused" {
			switch r.Reason {
			case "configuration_changed", "authorization_changed", "rate_limited", "source_invalid", "source_changed", "source_unavailable":
			default:
				return storageError()
			}
		} else if r.Reason != "" {
			return storageError()
		}
		if err := validateOperationPages(ctx, tx, r); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var orphan bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM history_collection_pages p LEFT JOIN history_collections c ON c.project_id=p.project_id AND c.id=p.collection_id WHERE c.id IS NULL) OR EXISTS(SELECT 1 FROM history_collection_seen s LEFT JOIN history_collection_pages p ON p.project_id=s.project_id AND p.collection_id=s.collection_id AND p.id=s.page_id WHERE p.id IS NULL)`).Scan(&orphan); err != nil {
		return err
	}
	if orphan {
		return storageError()
	}
	return nil
}

func validateOperationPages(ctx context.Context, tx *sql.Tx, r retainedOperation) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,sequence,pass_number,reader_fingerprint,pull_number,resource,page_number,record_count,body_sha256,CASE WHEN typeof(body_json)='text' AND length(CAST(body_json AS BLOB))<=? THEN body_json END,created_at FROM history_collection_pages WHERE project_id=? AND collection_id=? ORDER BY sequence`, maxCaptureBytes, r.ProjectID, r.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	// Use the retained primary key for each expected fact. The total count
	// below also rejects surplus bindings without scanning the pass per page.
	seen, err := tx.PrepareContext(ctx, `SELECT project_id,page_id FROM history_collection_seen WHERE collection_id=? AND pass_number=? AND record_id=?`)
	if err != nil {
		return err
	}
	defer seen.Close()
	var pages, records, pass int64
	var previous *Capture
	var previousPosition Position
	var previousReader string
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var item PageSummary
		var reader string
		var stored sql.NullString
		if err := rows.Scan(&item.ID, &item.Sequence, &item.PassNumber, &reader, &item.PullNumber, &item.Resource, &item.Page, &item.Count, &item.SHA256, &stored, &item.CreatedAt); err != nil {
			return err
		}
		if !stored.Valid {
			return storageError()
		}
		body := []byte(stored.String)
		hash := sha256.Sum256(body)
		var c Capture
		if !pagePattern.MatchString(item.ID) || item.Sequence != pages+1 || item.PassNumber < 1 || item.PassNumber < pass || !digestPattern.MatchString(reader) || !validTime(item.CreatedAt) || hex.EncodeToString(hash[:]) != item.SHA256 || strictjson.Decode(body, &c) != nil {
			return storageError()
		}
		position, ids, err := validateCapture(r, c)
		if err != nil || c.PullNumber != item.PullNumber || c.Resource != item.Resource || c.Page != item.Page || int64(c.Count) != item.Count {
			return storageError()
		}
		canonical, err := json.Marshal(c)
		if err != nil || !bytes.Equal(canonical, body) {
			return storageError()
		}
		if previous == nil {
			if position != start() {
				return storageError()
			}
		} else {
			if previous.Next == nil {
				return storageError()
			}
			expected := *previous.Next
			if item.PassNumber == pass {
				if position != expected || position.Resource != previousPosition.Resource || position.PullIndex != previousPosition.PullIndex || reader != previousReader {
					return storageError()
				}
			} else {
				expected.Page = 1
				// Moving on to the next resource spends one pass itself. Only
				// a separate resume, with its own pass, can change the reader.
				automatic := position.Resource != previousPosition.Resource || position.PullIndex != previousPosition.PullIndex
				if position != expected || automatic && item.PassNumber-pass == 1 && reader != previousReader {
					return storageError()
				}
			}
		}
		for _, id := range ids {
			var project, page string
			err := seen.QueryRowContext(ctx, r.ID, item.PassNumber, id).Scan(&project, &page)
			if err != nil || project != r.ProjectID || page != item.ID {
				if err != nil && err != sql.ErrNoRows {
					return err
				}
				return storageError()
			}
		}
		pages, records, pass = pages+1, records+item.Count, item.PassNumber
		previous, previousPosition, previousReader = &c, position, reader
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var seenCount int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM history_collection_seen WHERE project_id=? AND collection_id=?`, r.ProjectID, r.ID).Scan(&seenCount); err != nil {
		return err
	}
	// Each stored page took two revisions, its claim and its capture.
	if pages != r.PageCount || pages > (r.Revision-1)/2 || records != r.RecordCount || seenCount != records || r.PassNumber < pass {
		return storageError()
	}
	if previous == nil {
		if r.Position != start() || r.State == "completed" {
			return storageError()
		}
		return nil
	}
	if r.State == "completed" {
		if previous.Next != nil || r.Position != previousPosition || r.PassNumber != pass || r.fingerprint != previousReader {
			return storageError()
		}
		return nil
	}
	if previous.Next == nil {
		return storageError()
	}
	expected := *previous.Next
	automatic := expected.Resource != previousPosition.Resource || expected.PullIndex != previousPosition.PullIndex
	if r.PassNumber > pass {
		if automatic && r.PassNumber-pass == 1 && r.fingerprint != previousReader {
			return storageError()
		}
		expected.Page = 1
	} else if automatic || r.fingerprint != previousReader {
		return storageError()
	}
	if r.Position != expected {
		return storageError()
	}
	return nil
}
