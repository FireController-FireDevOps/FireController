package cli

import (
	"context"
	"io"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// statusInvocation covers the read-only answers the website also shows:
//
//	reviews next
//	reviews progress PR [PR...]
//	health stuck
//	health backups
//	health computers
//	jobs changes [--days N]
//	jobs questions [--person NAME] [--job JOB_ID] [--since TIME] [--state STATE] [--limit N] [--cursor CURSOR]
//	workers inboxes
//	workers wake-location [WORKER_ID]
type statusInvocation struct {
	operation, worker string
	pulls             []int64
	days              int
	questions         client.JobQuestionsOptions
}

func projectStatusOperation(operation string) bool {
	switch operation {
	case "reviews next", "reviews progress", "health stuck", "health backups", "health computers", "jobs changes", "jobs questions", "workers inboxes", "workers wake-location":
		return true
	}
	return false
}

func parseProjectStatus(operation string, args []string) (*statusInvocation, bool) {
	in := &statusInvocation{operation: operation}
	switch operation {
	case "reviews progress":
		for _, arg := range args {
			n, err := strconv.ParseInt(arg, 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != arg {
				return in, false
			}
			in.pulls = append(in.pulls, n)
		}
		return in, client.ValidateReviewProgressPulls(in.pulls) == nil
	case "jobs changes":
		if len(args) == 0 {
			return in, true
		}
		value, assigned := strings.CutPrefix(args[0], "--days=")
		if !assigned {
			if args[0] != "--days" || len(args) != 2 {
				return in, false
			}
			value = args[1]
		} else if len(args) != 1 {
			return in, false
		}
		n, err := strconv.Atoi(value)
		in.days = n
		return in, err == nil && n >= 1 && n <= 30 && strconv.Itoa(n) == value
	case "jobs questions":
		return in, parseJobQuestions(args, &in.questions)
	case "workers wake-location":
		if len(args) == 1 && validResourceID(args[0]) {
			in.worker = args[0]
			return in, true
		}
	}
	return in, len(args) == 0
}

func parseJobQuestions(args []string, out *client.JobQuestionsOptions) bool {
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		flag, value, assigned := strings.Cut(args[i], "=")
		if !assigned {
			i++
			if i == len(args) {
				return false
			}
			value = args[i]
		}
		if seen[flag] || value == "" {
			return false
		}
		seen[flag] = true
		switch flag {
		case "--person":
			out.Person = value
		case "--job":
			out.JobID = value
		case "--since":
			out.Since = value
		case "--state":
			out.State = value
		case "--cursor":
			out.Cursor = value
		case "--limit":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 {
				return false
			}
			out.Limit = n
		default:
			return false
		}
	}
	return client.ValidateJobQuestions(*out) == nil
}

func executeProjectStatus(ctx, parent context.Context, c *client.Client, in *statusInvocation, stdout, stderr io.Writer) int {
	var value any
	var err error
	switch in.operation {
	case "reviews next":
		value, err = c.NextReviews(ctx)
	case "reviews progress":
		value, err = c.ReviewProgress(ctx, in.pulls)
	case "health stuck":
		value, err = c.StuckWork(ctx)
	case "health backups":
		value, err = c.BackupHealth(ctx)
	case "health computers":
		value, err = c.Computers(ctx)
	case "jobs changes":
		value, err = c.JobChanges(ctx, in.days)
	case "jobs questions":
		value, err = c.JobQuestions(ctx, in.questions)
	case "workers inboxes":
		value, err = c.WorkerInboxes(ctx)
	case "workers wake-location":
		if in.worker != "" {
			value, err = c.WorkerReach(ctx, in.worker)
		} else {
			value, err = c.WorkerReach(ctx)
		}
	}
	if err != nil {
		return reportClientError(stderr, err, parent)
	}
	return emit(stdout, stderr, value)
}

func projectStatusHelp(operation string) (operationHelpResponse, bool) {
	out := operationHelpResponse{Usage: "<bound launcher> " + operation, Required: []string{}, Optional: []string{}, Example: "<bound launcher> " + operation}
	switch operation {
	case "reviews next":
		out.Semantics = []string{"Which PR each review lane (hosted, cli) takes next, or the reason it takes none, as the website shows it. ready with selection automatic means planning will pick it; held and unknown give a reason; queued_priority is the first PR with work left on that lane.", "Reads the retained answer only: no source refresh, review request or merge authority."}
		out.Documentation = "docs/next-reviews.md"
	case "reviews progress":
		out.Usage += " PR [PR...]"
		out.Required = []string{"PR (1 to 100 different pull request numbers)"}
		out.Semantics = []string{"Where each PR stands on both review lanes: rounds used and allowed, what is running, and what a waiting review waits for (place in the queue, requested or not, and place_behind, the PR before it; wait, wait_chat_limit, queue, source_retry, reply_wait, deployment_draining, hosted_cooldown_until, hosted_cooldown_chat_limit, hosted_lane_hold), as the website shows it.", "One retained read; no provider work."}
		out.Example += " 41 42"
		out.Documentation = "docs/review-round-controls.md"
	case "health stuck":
		out.Semantics = []string{"This project's stuck work, as in the website's banner: a queued PR nobody is moving or with no review owner, a quiet job, a worker that never started or a stalled review. Any project reader may read it; it needs no instance health access."}
		out.Documentation = "docs/instance-health.md"
	case "health backups":
		out.Semantics = []string{"The recorded state of the local backup, each offsite copy and the last restore test, as in the website's footer. Starts no backup and contacts no storage provider."}
		out.Documentation = "docs/backups.md"
	case "health computers":
		out.Semantics = []string{"The computers this project's agents run on, as on the website's Health page: state (ok, tight, worse, quiet, off), the latest memory, stall and disk reading, the biggest users, and what FireController recently saw and did.", "While steps_on is false, FireController only reports and did says what it would have done. Turn the steps on with settings set settings.workers.computer_steps act."}
		out.Documentation = "docs/computer-health.md"
	case "jobs changes":
		out.Usage += " [--days N]"
		out.Optional = []string{"--days N (1-30, default 14)"}
		out.Semantics = []string{"The What changed page: the entries agents wrote with jobs update --what-changed, newest first. at_is_latest_possible_start=true means the change was written by at, not necessarily on that date."}
		out.Documentation = "docs/job-summaries.md"
	case "jobs questions":
		out.Usage += " [--person NAME|USER_ID] [--job JOB_ID] [--since TIME] [--state open|replied|answered|withdrawn] [--limit N] [--cursor CURSOR]"
		out.Optional = []string{"--person NAME|USER_ID (who answered)", "--job JOB_ID", "--since TIME (such as 2026-12-31T00:00:00Z; answered since, or asked since when unanswered)", "--state open|replied|answered|withdrawn (replied waits for the agent, answered is settled)", "--limit N (1-100, default 20)", "--cursor CURSOR"}
		out.Semantics = []string{"Every answer people gave to agents' questions across the project, newest first, finished jobs included: what was asked, the options and recommendation, the answer and who gave it. A question that waits for an answer, or was withdrawn without one, has a row with no answer.", "as_recommended compares the exact texts, so a typed answer that agrees in other words is false. It is left out when nothing was recommended.", "A page with long texts can end before the limit; continue with its cursor and the same filters."}
		out.Example += " --person Sam --since 2026-12-31T00:00:00Z"
		out.Documentation = "docs/job-questions.md"
	case "workers inboxes":
		out.Semantics = []string{"Every worker with its roles, its active jobs and what waits in its inbox (questions, messages and FireController's own notices), as on the website's Workers page: the longest-waiting open question first, then messages, then by name. waiting_since is the oldest open question, or else the oldest message.", "Marks nothing seen. Read one worker's messages with inbox list --worker WORKER_ID."}
		out.Documentation = "docs/browser-guide.md"
	case "workers wake-location":
		out.Usage += " [WORKER_ID]"
		out.Optional = []string{"WORKER_ID (default: the bound worker)"}
		out.Semantics = []string{"Whether the worker can be woken, and where: where it last said its agent lives. Revision 0 means no claim. Set it with workers wake-claim.", "contact says whether an agent is connected now (attached) and when FireController last heard from it; a null last_seen_at means not lately. If that couldn't be checked, contact_error says so instead and the address still stands."}
		out.Documentation = "docs/worker-wake.md"
	default:
		return operationHelpResponse{}, false
	}
	return out, true
}
