// Package historycollect validates retained, untrusted historical provider facts.
package historycollect

import (
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const maxPage = 2147483647

func validRepositoryID(id int64) bool { return id >= 1 && id <= 9007199254740991 }

// Selection is deliberately finite. More operations may select more history;
// this bound is not a retained project-history quota.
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

func invalid() error {
	return core.Fail("validation_failed", "Select distinct PR numbers and a valid collection position.", 400)
}

// Normalize owns its slice, so callers cannot change queued selection by
// mutating their input after validation.
func Normalize(s Selection) (Selection, error) {
	if len(s.PullNumbers) < 1 || len(s.PullNumbers) > 100 {
		return Selection{}, invalid()
	}
	seen := make(map[int64]bool, len(s.PullNumbers))
	out := Selection{PullNumbers: append([]int64(nil), s.PullNumbers...)}
	for _, n := range out.PullNumbers {
		if n < 1 || n > maxPage || seen[n] {
			return Selection{}, invalid()
		}
		seen[n] = true
	}
	return out, nil
}

func Start() Position { return Position{Resource: "pull", Page: 1} }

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
