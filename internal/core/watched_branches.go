package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxWatchedBranches bounds a project's stored branch selections.
// This slice stores selections and revisions only; it does not poll GitHub
// or raise branch CI health issues.
const MaxWatchedBranches = 10

// WatchedBranches is one project's current list. Revision 0 means never set.
type WatchedBranches struct {
	ProjectID string   `json:"project_id"`
	Branches  []string `json:"branches"`
	Revision  int64    `json:"revision"`
	UpdatedAt string   `json:"updated_at,omitempty"`
}

// ValidBranchName accepts a plain Git branch name (no refs/heads/ prefix).
func ValidBranchName(value string) bool {
	return value != "HEAD" && validRetainedBranchName(value)
}

func validRetainedBranchName(value string) bool {
	if value == "" || len(value) > 200 || !utf8.ValidString(value) || strings.HasPrefix(value, "-") || strings.HasPrefix(value, "refs/") || strings.HasSuffix(value, ".") || strings.Contains(value, "..") || strings.Contains(value, "@{") || value == "@" {
		return false
	}
	if strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || strings.ContainsRune("~^:?*[\\", r)
	}) >= 0 {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// ValidWatchedBranches accepts zero to MaxWatchedBranches distinct names.
func ValidWatchedBranches(branches []string) bool {
	return validWatchedBranches(branches, false)
}

// Keep pre-validation selections readable so an operator can replace them.
func validWatchedBranches(branches []string, retained bool) bool {
	if branches == nil || len(branches) > MaxWatchedBranches {
		return false
	}
	seen := map[string]bool{}
	for _, b := range branches {
		if !validRetainedBranchName(b) || b == "HEAD" && !retained || seen[b] {
			return false
		}
		seen[b] = true
	}
	return true
}

// ReadWatchedBranches returns a project's list; an unset project has none.
func ReadWatchedBranches(ctx context.Context, q querier, project string) (WatchedBranches, error) {
	out := WatchedBranches{ProjectID: project, Branches: []string{}}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT branches_json,revision,updated_at FROM project_watched_branches WHERE project_id=?`, project).Scan(&raw, &out.Revision, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, storageError(err)
	}
	if json.Unmarshal([]byte(raw), &out.Branches) != nil || !validWatchedBranches(out.Branches, true) {
		return out, Fail("storage_unavailable", "Stored watched branches are unavailable.", 500)
	}
	return out, nil
}

// ReplaceWatchedBranches sets a project's list under an exact revision guard
// (0 for a project never set).
func ReplaceWatchedBranches(ctx context.Context, tx *sql.Tx, project, actor string, expected int64, branches []string, now time.Time) (WatchedBranches, error) {
	if expected < 0 || expected == math.MaxInt64 || !ValidWatchedBranches(branches) {
		return WatchedBranches{}, Fail("validation_failed", "Give zero to ten distinct plain branch names, such as main and develop.", 400)
	}
	current, err := ReadWatchedBranches(ctx, tx, project)
	if err != nil {
		return current, err
	}
	if current.Revision != expected {
		return current, &Error{Code: "revision_conflict", Message: "The watched branches changed; read them again and retry with the current revision.", Status: 409, Details: map[string]int64{"current_revision": current.Revision}}
	}
	raw, err := json.Marshal(branches)
	if err != nil {
		return current, err
	}
	at := ReceiptTimestamp(now)
	if _, err = tx.ExecContext(ctx, `INSERT INTO project_watched_branches(project_id,branches_json,revision,actor_id,updated_at) VALUES(?,?,1,?,?)
 ON CONFLICT(project_id) DO UPDATE SET branches_json=excluded.branches_json,revision=revision+1,actor_id=excluded.actor_id,updated_at=excluded.updated_at`, project, string(raw), actor, at); err != nil {
		return current, storageError(err)
	}
	return WatchedBranches{ProjectID: project, Branches: branches, Revision: expected + 1, UpdatedAt: at}, nil
}

// ProjectBranchWatch is one project's non-empty list with its repository.
type ProjectBranchWatch struct {
	ProjectID, ProjectName, Repository string
	RepositoryID, Revision             int64
	Branches                           []string
}

// AllWatchedBranches lists every unarchived project's non-empty list, for the
// strict callers. Read-only.
func AllWatchedBranches(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]ProjectBranchWatch, error) {
	watches, unreadable, err := WatchedBranchRoster(ctx, q)
	if err == nil && len(unreadable) != 0 {
		err = UnreadableWatchedBranchesError()
	}
	if err != nil {
		return nil, err
	}
	return watches, nil
}

// UnreadableWatchedBranchesError reports invalid retained data without echoing it.
func UnreadableWatchedBranchesError() error {
	return Fail("storage_unavailable", "Stored watched branches are unavailable.", 500)
}

// WatchedBranchRoster isolates only retained watch-list validation failures.
// SQL query, scan and iteration errors mean the whole snapshot is untrusted.
func WatchedBranchRoster(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]ProjectBranchWatch, map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT w.project_id,p.name,p.repository,p.github_repository_id,w.revision,w.branches_json FROM project_watched_branches w JOIN projects p ON p.id=w.project_id
 WHERE NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=w.project_id) ORDER BY w.project_id`)
	if err != nil {
		return nil, nil, storageError(err)
	}
	defer rows.Close()
	var out []ProjectBranchWatch
	unreadable := make(map[string]bool)
	for rows.Next() {
		var p ProjectBranchWatch
		var raw string
		if err = rows.Scan(&p.ProjectID, &p.ProjectName, &p.Repository, &p.RepositoryID, &p.Revision, &raw); err != nil {
			return nil, nil, storageError(err)
		}
		if json.Unmarshal([]byte(raw), &p.Branches) != nil || !validWatchedBranches(p.Branches, true) {
			unreadable[p.ProjectID] = true
			continue
		}
		if len(p.Branches) > 0 {
			out = append(out, p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, storageError(err)
	}
	return out, unreadable, nil
}
