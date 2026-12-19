// Package gitref validates Git reference names without repository access.
package gitref

import (
	"strings"
	"unicode"
)

// ValidBranchName accepts a plain Git branch name (no refs/heads/ prefix).
func ValidBranchName(value string) bool {
	if value == "" || value == "HEAD" || len(value) > 200 || strings.HasPrefix(value, "-") || strings.HasPrefix(value, "refs/") || strings.HasSuffix(value, ".") || strings.Contains(value, "..") || strings.Contains(value, "@{") || value == "@" {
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
