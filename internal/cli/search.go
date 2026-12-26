package cli

import (
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// parseSearch reads `search all|jobs|notes|findings QUERY [--limit N] [--cursor C]`.
func searchOperation(operation string) bool {
	switch operation {
	case "all", "jobs", "notes", "findings":
		return true
	}
	return false
}

func parseSearch(operation string, args []string) (*client.SearchOptions, bool) {
	out := &client.SearchOptions{}
	switch operation {
	case "all":
	case "jobs":
		out.Kind = "job"
	case "notes":
		out.Kind = "note"
	case "findings":
		out.Kind = "finding"
	default:
		return nil, false
	}
	var words []string
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			words = append(words, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(args[i], "--") {
			words = append(words, args[i])
			continue
		}
		flag, value, assigned := strings.Cut(args[i], "=")
		if seen[flag] || flag != "--limit" && flag != "--cursor" {
			return nil, false
		}
		seen[flag] = true
		if !assigned {
			i++
			if i >= len(args) {
				return nil, false
			}
			value = args[i]
		}
		if flag == "--cursor" {
			// An explicitly empty cursor is the first page, like omission.
			out.Cursor = value
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			return nil, false
		}
		out.Limit = n
	}
	out.Query = strings.Join(words, " ")
	return out, client.ValidateSearchOptions(*out) == nil
}
