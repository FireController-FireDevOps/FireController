package client

import (
	"context"
	"strings"
	"unicode"
)

// WatchedBranches is a project's list of branches whose head CI the instance
// health monitor watches. Revision 0 means never set.
type WatchedBranches struct {
	ProjectID string   `json:"project_id"`
	Branches  []string `json:"branches"`
	Revision  int64    `json:"revision"`
	UpdatedAt string   `json:"updated_at,omitempty"`
}

// ValidWatchedBranch mirrors the service's plain branch name check.
func ValidWatchedBranch(value string) bool {
	if value == "" || len(value) > 200 || strings.HasPrefix(value, "-") || strings.HasPrefix(value, "refs/") || strings.HasSuffix(value, ".") || strings.Contains(value, "..") || strings.Contains(value, "@{") || value == "@" {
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

// ValidWatchedBranches accepts zero to ten distinct names.
func ValidWatchedBranches(branches []string) bool {
	if len(branches) > 10 {
		return false
	}
	seen := map[string]bool{}
	for _, b := range branches {
		if !ValidWatchedBranch(b) || seen[b] {
			return false
		}
		seen[b] = true
	}
	return true
}

func (c *Client) WatchedBranches(ctx context.Context) (WatchedBranches, error) {
	var result WatchedBranches
	if err := c.get(ctx, c.projectPath("watched-branches"), nil, true, &result); err != nil {
		return WatchedBranches{}, err
	}
	if result.ProjectID != c.identity.ProjectID || result.Revision < 0 || result.Branches == nil {
		return WatchedBranches{}, invalidResponse()
	}
	return result, nil
}
