package cli

import "strings"

var selectedOperationHelp = map[string]string{
	"map editorial":         "[--limit N] [--cursor CURSOR]",
	"map list":              "[--kind KIND] [--archived true|false] [--limit N] [--cursor CURSOR]",
	"map read":              "ENTRY_ID",
	"map create":            "--file ABSOLUTE_PATH --key KEY",
	"map replace":           "ENTRY_ID --file ABSOLUTE_PATH --expect-revision N --key KEY",
	"map update":            "ENTRY_ID --file ABSOLUTE_PATH --expect-revision N --key KEY",
	"map history":           "ENTRY_ID [--limit N] [--cursor CURSOR]",
	"map revision":          "ENTRY_ID REVISION",
	"workers pause-state":   "[--worker ID]",
	"workers pause-history": "[--worker ID] [--limit N] [--cursor CURSOR]",
	"workers pause":         "--reason TEXT --expect-revision N --key KEY [--worker ID]",
	"workers resume":        "--expect-revision N --key KEY [--worker ID]",
	"jobs primary":          "[--worker ID]",
	"jobs primary-history":  "[--worker ID] [--limit N] [--cursor CURSOR]",
	"jobs primary-set":      "JOB_ID --expect-revision N --key KEY [--worker ID]",
	"jobs primary-clear":    "--expect-revision N --key KEY [--worker ID]",
	"workers wake-report":   "[--hours N] [--limit N] [--worker ID]",
	"workers role":          "[--worker ID]",
	"workers role-set":      "--expect-revision N (--body TEXT | --body-file PATH) --key KEY [--worker ID]",
	"roles list":            "",
	"roles history":         "NAME [--limit N] [--cursor CURSOR]",
	"roles set":             "NAME (WORKER_ID | --holder WORKER_ID | --vacate) --expect-revision N --key KEY",
	"jobs create":           "--title TITLE [--brief TEXT | --brief-file PATH] [--worker ID] [--status active|parked|blocked|completed] --key KEY",
	"jobs update":           "JOB_ID --expect-revision N --key KEY [--title TITLE] [--brief TEXT | --brief-file PATH] [--worker ID] [--status STATUS] [--progress TEXT | --progress-file PATH] [--next TEXT | --next-file PATH] [--blocker TEXT] [--evidence REF]... [--add-blocker JSON | --clear-blocker ID --clear-reason TEXT] [--what-changed TITLE --what-changed-detail DETAIL [--expect-summary-revision N]]",
	"inbox send":            "--to WORKER_ID|role:NAME|job:JOB_ID (--body TEXT | --body-file PATH) [--reply-to MESSAGE_ID] --key KEY",
	"jobs status":           "JOB_ID",
	"inbox read":            "MESSAGE_ID",
	"inbox outbox":          "[--newest] [--unread] [--unacknowledged] [--limit N] [--cursor CURSOR]",
	"inbox list":            "[--worker ID] [--attention] [--newest] [--unread] [--unacknowledged] [--limit N] [--cursor CURSOR]",
	"inbox snapshot":        "[--newest] [--unread] [--unacknowledged] [--limit N] [--cursor CURSOR | --assignment-after EVENT_CURSOR]",
	"inbox events":          "--cursor EVENT_CURSOR [--limit N] [--wait-ms N] [--include-assignments]",
	"inbox wait":            "--cursor EVENT_CURSOR [--limit N] [--wait-seconds N] [--include-assignments]",
	"inbox thread":          "CONVERSATION_ID [--limit N] [--cursor CURSOR]",
	"notes list":            "[--worker ID | --all-workers] [--direct-only] [--job ID] [--phase TEXT] [--kind KIND] [--status STATUS] [--limit N] [--cursor CURSOR]",
	"notes read":            "NOTE_ID",
	"notes add":             "(--body TEXT | --body-file PATH) [--worker ID | --clear-worker] [--job ID] [--phase TEXT] [--kind KIND] --key KEY",
	"notes update":          "NOTE_ID --expect-revision N --key KEY [--body TEXT | --body-file PATH] [--worker ID | --clear-worker] [--job ID | --clear-job] [--phase TEXT | --clear-phase] [--kind KIND] [--status STATUS] [--reason TEXT]",
}

var selectedHelpGroups = map[string][]string{
	"roles": {"list", "set", "history"},
	"jobs":  {"create", "update", "read", "status", "history", "checklist-item", "summary", "summary-set", "changes", "primary", "primary-history", "primary-set", "primary-clear"},
	"inbox": {"send", "list", "outbox", "read", "snapshot", "events", "wait", "thread", "delivery"},
	"notes": {"list", "read", "add", "update"},

	"map":    {"editorial", "list", "read", "create", "replace", "update", "history", "revision"},
	"search": {"all", "jobs", "notes", "findings"},
}

func selectedHelpPath(args []string) (string, bool) {
	var path string
	if len(args) == 2 && (args[1] == "help" || args[1] == "--help") {
		if _, ok := selectedHelpGroups[args[0]]; ok {
			return args[0] + " help", true
		}
	}
	if len(args) == 2 && args[0] == "help" {
		if _, ok := selectedHelpGroups[args[1]]; ok {
			return args[1] + " help", true
		}
	}
	if len(args) != 3 {
		return "", false
	}
	if args[0] == "help" {
		path = args[1] + " " + args[2]
	} else if args[2] == "--help" {
		path = args[0] + " " + args[1]
	} else {
		return "", false
	}
	if _, ok := selectedOperationHelp[path]; ok {
		return path, true
	}
	for _, existing := range []string{"jobs read", "jobs history", "jobs checklist-item", "jobs summary", "jobs summary-set", "jobs changes", "inbox delivery", "search all", "search jobs", "search notes", "search findings"} {
		if path == existing {
			return path, true
		}
	}
	return "", false
}

func selectedDiscoveryHelp(operation string) (operationHelpResponse, bool) {
	if group, ok := strings.CutSuffix(operation, " help"); ok {
		if children, exists := selectedHelpGroups[group]; exists && group != "search" {
			out := operationHelpResponse{Usage: "<bound launcher> " + operation, Required: []string{}, Semantics: []string{"Selected command discovery, no profile, credential, input file or service access. Listing an operation grants no authority."}, Documentation: "docs/development.md"}
			for _, child := range children {
				out.Optional = append(out.Optional, group+" "+child+" --help")
			}
			out.Example = "<bound launcher> " + out.Optional[0]
			return out, true
		}
	}
	args, ok := selectedOperationHelp[operation]
	if !ok {
		return operationHelpResponse{}, false
	}
	out := operationHelpResponse{Usage: strings.TrimSpace("<bound launcher> " + operation + " " + args), Required: []string{}, Semantics: []string{"Local syntax only; execution uses the selected bound project and worker."}, Documentation: "docs/agent-client.md"}
	if strings.HasPrefix(operation, "jobs primary") || strings.HasPrefix(operation, "workers pause") || operation == "workers resume" {
		out.Documentation = "docs/worker-focus.md"
		if strings.HasPrefix(operation, "workers ") {
			out.Documentation = "docs/worker-pause.md"
		}
		out.Semantics = append(out.Semantics, "Defaults to the bound worker. --worker selects a worker in this project without changing the acting identity.")
		if strings.Contains(args, "--expect-revision") {
			out.Semantics = append(out.Semantics, "Use the target's current revision and keep the same key and request if the response is lost.")
		}
	}
	if operation == "workers wake-report" {
		out.Documentation = "docs/worker-wake.md"
		out.Semantics = append(out.Semantics, "Read-only bounded retained attention report. Project readers do not receive inbox or wake destination details. Delivery attempts, deliveries, and next-fire timing are unknown.")
	}
	if operation == "map editorial" {
		out.Semantics = append(out.Semantics, "Read one complete active-entry page, ordered by position then ID. Default 5, maximum 10; keep the exact editorial cursor. No provider work, history or mutation.")
		out.Documentation = "docs/project-map.md"
	}
	if operation == "jobs status" {
		out.Semantics = append(out.Semantics, "Read only compact current state and bounded previews; no brief, full evidence, additional job read or provider work.")
	}
	if operation == "inbox read" {
		out.Semantics = append(out.Semantics, "Read one exact immutable message; never mark seen or acknowledged.")
	}
	if operation == "inbox outbox" || operation == "inbox list" || operation == "inbox snapshot" {
		out.Semantics = append(out.Semantics, "Read-only: never mark seen or acknowledged. --newest changes insertion ordering only; use --unacknowledged for pending messages. Keep the same filters on continuation.")
	}
	if operation == "inbox send" {
		out.Semantics = append(out.Semantics, "--reply-to retains the parent and conversation, not an implied recipient. A fresh role:NAME or job:JOB_ID address chooses the current holder or assignee at commit, including on replies. To reply to the same counterpart, use its exact, unambiguous retained worker ID. An exact-key replay preserves the original resolved delivery.")
		out.Documentation = "docs/local-api.md"
	}
	if operation == "roles set" {
		out.Semantics = append(out.Semantics, "Use --holder=WORKER_ID or --holder WORKER_ID for an option-looking retained holder (for example --holder=--vacate). The separate --vacate option clears the role; holder forms and vacancy are mutually exclusive.")
		out.Documentation = "docs/project-roles.md"
	}
	if operation == "jobs update" {
		out.Semantics = append(out.Semantics, "What changed requires both --what-changed and --what-changed-detail. Include --expect-summary-revision to guard against a newer summary; omission retains legacy last-write-wins summary replacement under the required job revision. Explicit empty values clear the current entry.")
	}
	if strings.Contains(args, "-file PATH") {
		out.Semantics = append(out.Semantics, "File and inline forms are mutually exclusive; bounded owner-private regular UTF-8 files preserve their exact bytes. No path or content is echoed on admission failure.")
	}
	if strings.HasPrefix(operation, "map ") {
		out.Documentation = "docs/project-map.md"
	}
	return out, true
}
