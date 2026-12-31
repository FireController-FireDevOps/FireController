package mcpadapter

import (
	"context"
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// projectStatusCall is one read-only answer the website also shows.
type projectStatusCall struct {
	name  string
	pulls []int64
	days  int
}

func projectStatusTool(name string) bool {
	switch name {
	case "review_next_read", "review_progress_read", "health_stuck_work_list", "backup_health_read", "health_computers_list", "job_changes_list", "worker_inboxes_list":
		return true
	}
	return false
}

// exactInteger also accepts 42.0, which JSON Schema counts as an integer.
func exactInteger(raw json.RawMessage) (int64, bool) {
	normalized, err := normalizeIntegerArgument(raw)
	if err != nil {
		return 0, false
	}
	var n int64
	err = json.Unmarshal(normalized, &n)
	return n, err == nil
}

func projectStatusArguments(name string, raw json.RawMessage) (arguments, error) {
	var args arguments
	in := &projectStatusCall{name: name}
	valid := projectStatusTool(name) && len(raw) <= 8192
	switch name {
	case "review_progress_read":
		var input struct {
			PullNumbers []json.RawMessage `json:"pull_numbers"`
		}
		valid = valid && ownerDecode(raw, &input, "pull_numbers")
		for _, value := range input.PullNumbers {
			n, ok := exactInteger(value)
			in.pulls, valid = append(in.pulls, n), valid && ok
		}
		valid = valid && client.ValidateReviewProgressPulls(in.pulls) == nil
	case "job_changes_list":
		var input struct {
			Days json.RawMessage `json:"days"`
		}
		valid = valid && ownerDecode(raw, &input)
		if valid && input.Days != nil {
			n, ok := exactInteger(input.Days)
			in.days, valid = int(n), ok && n >= 1 && n <= 30
		}
	default:
		valid = valid && ownerDecode(raw, &struct{}{})
	}
	if !valid {
		return args, invalidArguments()
	}
	args.projectStatus = in
	return args, nil
}

func executeProjectStatusTool(ctx context.Context, c *client.Client, in *projectStatusCall) (any, error) {
	switch in.name {
	case "review_next_read":
		return c.NextReviews(ctx)
	case "review_progress_read":
		return c.ReviewProgress(ctx, in.pulls)
	case "health_stuck_work_list":
		return c.StuckWork(ctx)
	case "backup_health_read":
		return c.BackupHealth(ctx)
	case "health_computers_list":
		return c.Computers(ctx)
	case "worker_inboxes_list":
		return c.WorkerInboxes(ctx)
	case "job_changes_list":
		return c.JobChanges(ctx, in.days)
	default:
		return nil, invalidArguments()
	}
}

func jobChangesArguments(data json.RawMessage) (arguments, error) {
	var args arguments
	var input struct {
		Days json.RawMessage `json:"days"`
	}
	if !ownerDecode(data, &input) {
		return args, invalidArguments()
	}
	if input.Days != nil {
		normalized, err := normalizeIntegerArgument(input.Days)
		if err != nil || json.Unmarshal(normalized, &args.changesDays) != nil || args.changesDays < 1 || args.changesDays > 30 {
			return args, invalidArguments()
		}
	}
	return args, nil
}

func jobChangesDefinition() definition {
	return definition{"job_changes_list", "Read the What changed page: entries from explicitly authored job summaries, newest first. at_is_latest_possible_start=true means written by at, not necessarily on that date. Optional days, 1-30 (default 14). Read-only.", map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"days": map[string]any{"type": "integer", "minimum": 1, "maximum": 30},
	}}}
}
