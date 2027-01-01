package cli

import (
	"io"
	"strings"
)

type operationHelpResponse struct {
	Usage         string            `json:"usage"`
	Required      []string          `json:"required"`
	Optional      []string          `json:"optional"`
	Semantics     []string          `json:"semantics"`
	Example       string            `json:"example"`
	FileExample   map[string]any    `json:"file_example,omitempty"`
	FileFields    map[string]string `json:"file_fields,omitempty"`
	Next          string            `json:"next,omitempty"`
	Documentation string            `json:"documentation"`
}

func emitOperationHelp(operation string, stdout, stderr io.Writer) int {
	if help, ok := selectedDiscoveryHelp(operation); ok {
		return emit(stdout, stderr, help)
	}
	switch operation {
	case "search help":
		return emit(stdout, stderr, operationHelpResponse{Usage: "<bound launcher> search help", Optional: []string{"search all --help", "search jobs --help", "search notes --help", "search findings --help"}, Semantics: []string{"Search discovers matching retained records through the bound project. Help is local."}, Example: "<bound launcher> search jobs --help", Documentation: "docs/search.md"})
	case "search all", "search jobs", "search notes", "search findings":
		usage := "<bound launcher> " + operation + " QUERY [--limit N]"
		if operation != "search all" {
			usage += " [--cursor CURSOR]"
		}
		return emit(stdout, stderr, operationHelpResponse{Usage: usage, Required: []string{"Query words or quoted phrase"}, Semantics: []string{"Read only the bound project; no provider access. Use 1–12 terms (unquoted words or closed quoted phrases) and at most 200 UTF-8 bytes. Punctuation and emoji separate independent unquoted words. One-code-point folded words match exactly; longer words also match words starting with them. A quoted phrase matches consecutive exact words in order. The query must contain literal double quotes; shell grouping quotes alone do not create a phrase. The example uses POSIX shell quoting. Place options before -- to search literal option-looking words, for example search notes -- --force. Use the cursor only with the same query and selected kind."}, Example: "fc " + operation + ` '"restore backup"'`, Documentation: "docs/search.md"})
	case "jobs changes":
		return emit(stdout, stderr, operationHelpResponse{Usage: "<bound launcher> jobs changes [--days N]", Optional: []string{"--days N (1-30, default 14)"}, Semantics: []string{"Read explicitly authored What changed notes, newest first. at_is_latest_possible_start=true means written by at, not necessarily on that date."}, Example: "<bound launcher> jobs changes --days 7", Documentation: "docs/job-summaries.md"})
	case "jobs read":
		return emit(stdout, stderr, operationHelpResponse{Usage: "<bound launcher> jobs read JOB_ID [--include-blockers]", Required: []string{"Exact current job ID"}, Semantics: []string{"Read current progress. Typed waits are an explicit expansion; no additional endpoint or provider call."}, Example: "<bound launcher> jobs read JOB_ID --include-blockers", Documentation: "docs/job-context.md"})
	case "jobs history":
		return emit(stdout, stderr, operationHelpResponse{Usage: "<bound launcher> jobs history JOB_ID [--limit N --cursor CURSOR | --revision N]", Required: []string{"Exact job ID"}, Semantics: []string{"Read one archive page or one explicitly retained revision. Never fall back to current state."}, Example: "<bound launcher> jobs history JOB_ID --revision 5", Documentation: "docs/job-context.md"})
	case "jobs checklist-item":
		return emit(stdout, stderr, operationHelpResponse{Usage: "<bound launcher> jobs checklist-item JOB_ID ITEM_ID --done true|false --expect-checklist-revision N --key KEY", Required: []string{"Exact job ID, retained item ID, current checklist revision, boolean and mutation key"}, Semantics: []string{"Edit only an existing item's completion under its independent checklist guard. For an item ID starting with a dash, place the options first, then -- JOB_ID ITEM_ID."}, Example: "<bound launcher> jobs checklist-item JOB_ID ITEM_ID --done true --expect-checklist-revision 5 --key KEY", Documentation: "docs/job-progress.md"})
	case "jobs summary":
		return emit(stdout, stderr, operationHelpResponse{Usage: "<bound launcher> jobs summary JOB_ID", Required: []string{"Exact job ID"}, Semantics: []string{"Read explicitly authored summary prose. Does not copy or expose the private brief."}, Example: "<bound launcher> jobs summary JOB_ID", Documentation: "docs/job-summaries.md"})
	case "jobs summary-set":
		return emit(stdout, stderr, operationHelpResponse{Usage: "<bound launcher> jobs summary-set JOB_ID --expect-revision N --expect-summary-revision N --title TITLE (--body BODY | --body-file PATH) --key KEY", Required: []string{"Exact job ID, current job and summary revisions, title, exactly one of --body or --body-file, and mutation key"}, Semantics: []string{"Edit explicitly authored summary prose without publishing it.", "Clear the summary with --title= and --body=. For multiline Markdown, use --body-file."}, Example: "<bound launcher> jobs summary-set JOB_ID --expect-revision 7 --expect-summary-revision 2 --title Progress --body-file summary.md --key update-summary-1", Documentation: "docs/job-summaries.md"})
	}
	if command, ok := strings.CutPrefix(operation, "reviews "); ok && isReviewQueueChangeCommand(command) {
		return emitReviewQueueChangeHelp(command, stdout, stderr)
	}
	if help, ok := ownerManagementHelp(operation); ok {
		return emit(stdout, stderr, help)
	}
	if operation == "inbox delivery" {
		return emit(stdout, stderr, operationHelpResponse{
			Usage:         "<bound launcher> inbox delivery MESSAGE_ID",
			Required:      []string{"Stable message ID from an authorized inbox view"},
			Semantics:     []string{"Read one stored receipt and its workflow state. No message body, receipt changes, or provider work. Use the bound project profile."},
			Example:       "<bound launcher> inbox delivery MESSAGE_ID",
			Documentation: "skills/firecontroller-use/references/coordination.md",
		})
	}
	if operation == "health help" {
		return emit(stdout, stderr, operationHelpResponse{
			Usage: "<bound launcher> health list|read|resolve|settings|settings-set|test-push|report",
			Semantics: []string{
				"health list [--all] [--limit N] (defaults to open issues, limit 50; limit 1-100)",
				"health read ISSUE_ID",
				"health resolve ISSUE_ID --note TEXT --key KEY",
				"health settings",
				"health settings-set --home PROJECT_ID [--operator WORKER_ID]... --key KEY (replaces the roster; no operators clears it; maximum 16)",
				"health test-push --key KEY (can send again on retry; check the topic first after an unclear result)",
				"health report KIND --state open|resolved [--detail TEXT] [--reference ID] [--worker WORKER_ID] --key KEY",
				"Report kinds: wake_failed, wake_stuck, controller_fault. Only controller_fault accepts --reference. Reports default to the bound worker.",
			},
			Example:       "<bound launcher> health list --all --limit 20",
			Documentation: "docs/instance-health.md",
		})
	}
	usage := "<bound launcher> reviews operations [--pr NUMBER] [--channel cli|hosted] [--all] [--limit N] [--cursor CURSOR]"
	semantics := "Read one compact newest-first page of retained project operations. Default five pending; --all includes held and terminal history. Reuse the same filters with a cursor. No provider reads, automatic pagination, execution or retry."
	documentation := "docs/review-operations.md"
	if operation == "operation-control" {
		documentation = "docs/retained-review-quota-controls.md"
		usage = "<bound launcher> reviews operation-control OPERATION_ID --action pause|resume|cancel --expect-revision N --key KEY"
		semantics = "Control only a queued, undispatched operation using its current revision and explicit key. Pause retains the retry deadline; resume permits the same request to recheck when due. Cancel withdraws intent, never an issued provider request. Preserve exact request and key after unknown outcome. No changes to grants, taper, findings or project pause."
	}
	if operation == "decision-compare" {
		return emit(stdout, stderr, operationHelpResponse{Usage: "<bound launcher> reviews decision-compare --channel cli|hosted --pr N --older-sequence N --newer-sequence N [--limit N]", Semantics: []string{"Compare two explicit decisions for the same pull in one retained local page; never refetch a provider or run a selection."}, Documentation: "docs/review-history-growth.md"})
	}
	if isLaneAuditCommand(operation) {
		usage := "<bound launcher> reviews " + operation + " --channel cli|hosted"
		if operation == "decision-history" {
			usage += " [--before N] [--limit N]"
		}
		return emit(stdout, stderr, operationHelpResponse{Usage: usage, Semantics: []string{"Read retained local lane facts only. Does not run or admit a review."}, Documentation: "docs/review-lane-diagnostics.md"})
	}
	if operation == "activity" {
		return emit(stdout, stderr, operationHelpResponse{Usage: "<bound launcher> reviews activity [--hours N | --since TIME --until TIME] [--timezone IANA] [--pr N]", Semantics: []string{"Read bounded retained project activity. Does not call a provider or start a review."}, Documentation: "docs/review-activity.md"})
	}
	if operation == "deferred" {
		return emit(stdout, stderr, operationHelpResponse{
			Usage:         "<bound launcher> reviews deferred [--pr N] [--limit N] [--cursor CURSOR]",
			Semantics:     []string{"List current retained deferred decisions in a single bounded page. No provider call, decision or fix."},
			Documentation: "docs/review-routes.md",
		})
	}
	if operation == "actions-job-log" {
		return emit(stdout, stderr, operationHelpResponse{
			Usage:         "<bound launcher> reviews actions-job-log --job ID [--offset BYTES | --scan-from BYTES]",
			Required:      []string{"Positive Actions job ID"},
			Semantics:     []string{"Read failure excerpts and tail, resume an interrupted scan, or page complete log lines. The provider read is bounded and never reruns the job."},
			Documentation: "docs/provider-observations.md",
		})
	}
	if operation == "actions-liveness" {
		return emit(stdout, stderr, operationHelpResponse{
			Usage:         "<bound launcher> reviews actions-liveness [--age-hours N] [--limit N]",
			Optional:      []string{"--age-hours N (1-720, default 24)", "--limit N (1-20, default 10)"},
			Semantics:     []string{"Explicit bounded provider read; age is not proof of a stall. Runner capacity is unknown. No cancellation, retries or required-CI verdict."},
			Documentation: "docs/provider-observations.md",
		})
	}
	if operation == "actions-run" {
		return emit(stdout, stderr, operationHelpResponse{
			Usage:         "<bound launcher> reviews actions-run --run N --attempt N [--limit N] [--wait-seconds N]",
			Required:      []string{"Positive workflow run ID", "Positive exact current attempt"},
			Optional:      []string{"--limit N (1-20, default 10)", "--wait-seconds N (0-900, default 0)"},
			Semantics:     []string{"Read bounded exact-attempt job counts and states. No logs, retries or required-CI verdict."},
			Documentation: "docs/provider-observations.md",
		})
	}
	if operation == "ci-wait" {
		documentation = "docs/ci-wait.md"
		usage = "<bound launcher> reviews ci-wait --target PR:HEAD[:BASE] [--after-observation PR:KEY] [--failure-workflow PR:ID] [--main-job PR:WORKFLOW_ID:EXACT_NAME] [--return-on-start PR] [--wait-seconds 0-900 (default 300)]"
		semantics = "Read-only CI for the actual PR comparison, using required contexts from the default merge branch. The outer state reports the wake condition; all_targets_passed requires every target. With --after-observation, an unchanged passed or failed verdict stays quiet. Without that baseline, any terminal result returns immediately. Pending checks alone do not wake this terminal wait. No enrollment or review request."
	}
	if operation == "operation" {
		usage = "<bound launcher> reviews operation OPERATION_ID [--wait-seconds N] [--diagnostics]"
		semantics = "Read compact retained state and original Hosted observer diagnostics; --diagnostics selects the full retained operation. Wait 0-900 seconds, default zero. A posted trigger or successful observer check proves neither provider activity nor completion. Detaching never cancels or retries the review."
	}
	if operation == "start" {
		usage = "<bound launcher> reviews start --channel cli|hosted --key KEY [--expect-pr NUMBER] [--expected-configuration-revision N] [--wait-seconds N]"
		semantics = "Explicitly select at most one review. Expected PR is an assertion, never a forced target. Wait 0-900 seconds, default two. Preserve the exact key and arguments after uncertain output. Terminal holds do not resume automatically."
	}
	if operation == "request" {
		usage = "<bound launcher> reviews request PR --channel cli|hosted --head SHA --expect-config N --key KEY [--wait-seconds N] [--out-of-order] [--override-file-limit]"
		semantics = "Use the full 40-character lowercase hexadecimal head SHA. A queued receipt confirms acceptance only. Keep the original key and arguments if the outcome is unclear. --out-of-order skips only the checks on earlier PRs in the stack. --override-file-limit skips only the project's optional file limit. Each applies to this request alone; every other check stays."
	}
	if operation == "start" || operation == "request" || operation == "operation" {
		semantics += " A CLI quota wait or Hosted cooldown can keep the same accepted operation for automatic rechecks of the original comparison. It does not authorize another CLI PR or round."
	}
	if operation == "run-read" {
		usage = "<bound launcher> reviews run-read --selection-id ID [--wait-seconds N]"
		semantics = "Read one retained selection and its linked operation. Wait 0-900 seconds, default zero. No new selection, provider work or automatic retry. Preserve original identities."
	}
	return emit(stdout, stderr, struct {
		Usage         string `json:"usage"`
		Semantics     string `json:"semantics"`
		Documentation string `json:"documentation"`
	}{usage, semantics, documentation})
}

func emitReviewQueueChangeHelp(command string, stdout, stderr io.Writer) int {
	const destination = " [--before PR | --after PR | --first | --last]"
	var selection string
	switch command {
	case "queue-add":
		selection = " PR" + destination + " [--review-closed] [--hosted-max N [--hosted-min N]] [--hosted-taper N] [--hosted-closed] [--cli-max N [--cli-min N]] [--cli-taper N] [--cli-closed]"
	case "queue-move":
		selection = " PR (--before PR | --after PR | --first | --last)"
	case "queue-remove":
		selection = " PR --reason superseded|defunct"
	case "queue-restore":
		selection = " PR" + destination
	case "queue-reorder":
		selection = " --order PR,PR[,PR...]"
	}
	return emit(stdout, stderr, operationHelpResponse{
		Usage:         "<bound launcher> reviews " + command + selection + " --expect-config N --key KEY",
		Required:      []string{"Current execution configuration revision", "Explicit idempotency key"},
		Semantics:     []string{"Updates scheduling and Delivery in one transaction. The action makes no provider calls and requests no review.", "Read reviews execution for the current revision. Preserve exact arguments, key and binding after an unknown outcome."},
		Documentation: "docs/review-execution.md#queue-membership",
	})
}
