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
	// questions is for job_questions_list.
	questions client.JobQuestionsOptions
}

func projectStatusTool(name string) bool {
	switch name {
	case "review_next_read", "review_progress_read", "health_stuck_work_list", "backup_health_read", "health_computers_list", "job_changes_list", "job_questions_list", "worker_inboxes_list":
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
	valid := len(raw) <= 8192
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
	case "job_questions_list":
		var input struct {
			Person string          `json:"person"`
			JobID  string          `json:"job_id"`
			Since  string          `json:"since"`
			State  string          `json:"state"`
			Limit  json.RawMessage `json:"limit"`
			Cursor string          `json:"cursor"`
		}
		valid = valid && ownerDecode(raw, &input)
		in.questions = client.JobQuestionsOptions{PageOptions: client.PageOptions{Cursor: input.Cursor}, Person: input.Person, JobID: input.JobID, Since: input.Since, State: input.State}
		if valid && input.Limit != nil {
			n, ok := exactInteger(input.Limit)
			in.questions.Limit, valid = int(n), ok && n >= 1 && n <= 100
		}
		valid = valid && client.ValidateJobQuestions(in.questions) == nil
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
	case "job_questions_list":
		return c.JobQuestions(ctx, in.questions)
	case "worker_inboxes_list":
		return c.WorkerInboxes(ctx)
	default:
		return c.JobChanges(ctx, in.days)
	}
}

func projectStatusDefinitions() []definition {
	object := func(properties map[string]any, required ...string) map[string]any {
		schema := map[string]any{"type": "object", "additionalProperties": false, "properties": properties}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	return []definition{
		{"review_next_read", "Read which PR each review lane (hosted, cli) takes next, or the reason it takes none, as the website shows it. ready with selection automatic means planning will pick it; held and unknown give a reason; queued_priority is the first PR with work left on that lane. Retained answer only: no source refresh, review request or merge authority.", object(map[string]any{})},
		{"review_progress_read", "Read where up to 100 PRs stand on both review lanes: rounds used and allowed, what is running, and what a waiting review waits for (place in the queue, requested or not, and place_behind, the PR before it; wait, wait_chat_limit, queue, source_retry, reply_wait, deployment_draining, hosted_cooldown_until, hosted_cooldown_chat_limit, hosted_lane_hold), as the website shows it. unreadable marks a PR whose saved review record cannot be read. Provider-free.", object(map[string]any{
			"pull_numbers": map[string]any{"type": "array", "minItems": 1, "maxItems": 100, "uniqueItems": true, "items": map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647}},
		}, "pull_numbers")},
		{"health_stuck_work_list", "List this project's stuck work, as in the website's banner: a queued PR nobody is moving or with no review owner, a quiet job, a worker that never started or a stalled review. Any project reader may read it. Read-only.", object(map[string]any{})},
		{"backup_health_read", "Read the recorded state of the local backup, each offsite copy and the last restore test, as in the website's footer. Starts no backup. Read-only.", object(map[string]any{})},
		{"health_computers_list", "List the computers this project's agents run on, as on the website's Health page: state (ok, tight, worse, quiet, off), the latest memory, stall and disk reading, Codex usage and credits, and the last Claude reading when known (sample and reset times in Unix seconds), the biggest users, and what FireController recently saw and did or, while steps_on is false, would have done. Read-only.", object(map[string]any{})},
		{"worker_inboxes_list", "List every worker with its roles, its active jobs and what waits in its inbox (questions, messages, FireController's own notices), as on the website's Workers page: the longest-waiting open question first. Marks nothing seen; read one worker's messages with inbox_list and its worker_id. Read-only.", object(map[string]any{})},
		{"job_changes_list", "Read the What changed page: the entries agents wrote with job_update what_changed, newest first. at_is_latest_possible_start=true means by the at date, not necessarily on it. Optional days, 1-30 (default 14). Read-only.", object(map[string]any{
			"days": map[string]any{"type": "integer", "minimum": 1, "maximum": 30, "default": 14},
		})},
		{"job_questions_list", "List what people were asked and answered across the project, newest first, finished jobs included: the question, options, recommendation, answer, who gave it and when. One row per answer, plus questions without one. as_recommended compares the exact texts and is left out when nothing was recommended. state is the question's state now: replied waits for the agent, answered is settled. A page with long texts can end before the limit; continue with cursor and the same filters. Read-only.", object(map[string]any{
			"person": map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Only answers this person gave: a name or ID from people_list."},
			"job_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
			"since":  map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "description": "RFC 3339 time. Answered since then, or asked since then when unanswered."},
			"state":  map[string]any{"type": "string", "enum": []string{"open", "replied", "answered", "withdrawn"}},
			"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 20},
			"cursor": map[string]any{"type": "string", "minLength": 1, "maxLength": 4096},
		})},
	}
}
