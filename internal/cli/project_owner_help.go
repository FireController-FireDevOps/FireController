package cli

func ownerManagementHelp(operation string) (operationHelpResponse, bool) {
	out := operationHelpResponse{Usage: "<bound launcher> " + operation, Required: []string{}, Optional: []string{}, Semantics: []string{"Uses only the selected project and acting worker. Management capability never grants permission to merge or request unauthorized provider work.", "For mutations, retain the exact request, binding and explicit key after an unknown outcome; no automatic retry."}, Documentation: "docs/review-execution.md"}
	switch operation {
	case "projects help":
		out.Optional = []string{"projects list --help", "projects create --help", "projects archive --help", "projects restore --help", "projects delete --help", "projects repository-set --help"}
		out.Semantics = []string{"Local help only. Listing shows the projects the credential can access. Archive, restore, delete and repository changes target only the bound project."}
		out.Documentation = "docs/project-lifecycle.md"
	case "credentials help":
		out.Optional = []string{"credentials list --help", "credentials label --help", "credentials grant --help", "credentials add --help", "credentials update --help", "credentials revoke --help"}
		out.Semantics = []string{"Project-manager access changes use this bound project. Grant accepts only a digest or local private credential-file reference; update preserves an existing binding under an exact permission-set guard. No raw token arguments or instance administration."}
		out.Documentation = "docs/local-api.md"
	case "workers help":
		out.Optional = []string{"workers create --help", "workers retirement --help", "workers retire --help", "workers list [--include-retired]", "workers wake-report --help", "workers pause-state --help", "workers pause-history --help", "workers pause --help", "workers resume --help"}
		out.Semantics = []string{"Local worker command index; no profile, credential or service access. Use operation --help for permissions and retirement guards."}
		out.Documentation = "docs/worker-retirement.md"
	case "reviews help":
		out.Optional = []string{"reviews policy --help", "reviews policy-configure --help", "reviews execution-configure --help", "reviews queue-add --help", "reviews queue-move --help", "reviews queue-remove --help", "reviews queue-restore --help", "reviews queue-reorder --help", "reviews start --help", "reviews run-read --help"}
		out.Semantics = []string{"Local review command index; no profile, credential or service access. Use operation --help for permissions and execution guards."}
	case "reviews policy":
		out.Documentation = "docs/review-controls.md"
		out.Optional = []string{"--effective-round-defaults"}
		out.Semantics = []string{"Read the current configured project review requirements and policy revision. No provider work or source refresh."}
	case "reviews policy-configure":
		out.Documentation = "docs/review-controls.md"
		out.Usage += " --file POLICY_JSON --key KEY"
		out.Required = []string{"--file (owner-private absolute JSON path)", "--key KEY"}
		out.FileExample = map[string]any{"expected_revision": 0, "required_channels": []string{"cli", "hosted"}, "paused_channels": []string{}, "max_review_files": 0}
		out.Semantics = append(out.Semantics, "Project manager; full policy replacement. max_review_files zero disables the optional project ceiling; provider restrictions remain independent. For initial configuration use expected_revision zero; reviews policy returns reviews_policy_unconfigured until configured. For replacement, read reviews policy for the current revision. Optional round_defaults provides hosted/cli objects with explicit minimum/maximum for newly initialized PR controls only. Optional round_size_tiers selects three ascending thresholds for new comparisons with retained exact size and cannot be combined with round_defaults. Omission uses legacy product defaults; existing controls and taper are unchanged. See docs/review-round-controls.md. No review request.")
	case "reviews execution-configure":
		out.Usage += " --file CONFIG_JSON --key KEY"
		out.Required = []string{"--file (owner-private absolute JSON path)", "--key KEY"}
		out.FileExample = map[string]any{"expected_revision": 1, "capability_id": "configured-capability", "mode": "stacked", "queue": []int{42}, "channels": []string{"cli", "hosted"}, "paused": false}
		out.Semantics = append(out.Semantics, "Project managers can replace execution configuration and its Delivery membership. Read reviews execution for the current revision and preserve the current capability_id. An empty queue is valid. The operation preserves retained history and review controls.")
	case "workers retirement", "workers retire":
		out.Usage += " WORKER_ID"
		out.Required = []string{"WORKER_ID"}
		out.Semantics = []string{"Retirement is one-way and preserves historical worker references. Unfinished assigned jobs, pending direct/assigned-job notes and unacknowledged messages block retirement. Reassign or resolve work and explicitly acknowledge messages first; nothing is moved or acknowledged automatically."}
		if operation == "workers retire" {
			out.Usage += " --key KEY"
			out.Required = append(out.Required, "--key KEY")
			out.Semantics = append(out.Semantics, "Project writer; atomic blocker checks run again at retirement. Retain the exact request/key after an uncertain result; no automatic retry.")
		} else {
			out.Semantics = append(out.Semantics, "Read-only preview reports total blocker counts and up to 20 IDs per category. It is not a reservation or a guarantee a later retirement will succeed.")
		}
		out.Documentation = "docs/worker-retirement.md"
	case "workers create":
		out.Usage += " --name TEXT --key KEY"
		out.Required = []string{"--name TEXT (1-200 UTF-8 bytes, no surrounding whitespace)", "--key KEY"}
		out.Semantics = append(out.Semantics, "Project writer; create one named worker. Does not change the acting worker, create credentials or start an agent.")
		out.Documentation = "docs/local-api.md"
	case "projects create":
		out.Usage += " --name TEXT --repository OWNER/REPO [--handle HANDLE] [--worker NAME] [--watch-branch B]... --key KEY"
		out.Required = []string{"--name TEXT", "--repository OWNER/REPO", "--key KEY"}
		out.Optional = []string{"--handle HANDLE", "--worker NAME (create the first worker)", "--watch-branch B (repeat for up to ten branches)"}
		out.Semantics = append(out.Semantics, "Register a project with an instance administrator or personal credential managing an active project. The creator manages the new project.")
		out.Documentation = "docs/project-lifecycle.md"
	case "projects list":
		out.Usage += " [--archived] [--limit N] [--cursor CURSOR]"
		out.Optional = []string{"--archived (include archived projects)", "--limit (1-100)", "--cursor CURSOR"}
		out.Semantics = []string{"List projects granted to the selected credential. Instance administrators see all projects. This leaves the binding unchanged. A continuation cursor must be used with the same archive filter; the response is one page."}
		out.Documentation = "docs/project-lifecycle.md"
	case "projects delete":
		out.Documentation = "docs/project-lifecycle.md#delete"
		out.Usage += " --confirm HANDLE --key KEY"
		out.Required = []string{"--confirm HANDLE", "--key KEY"}
		out.Semantics = []string{"Permanently delete the bound project after a database snapshot. Confirm its handle. Retry an uncertain response with the same key and confirmation."}
	case "projects archive", "projects restore":
		out.Usage += " --key KEY"
		out.Required = []string{"--key KEY"}
		out.Semantics = []string{"Project manager; archive or restore only the bound project. Archives are read-only and retained; nothing is deleted. Same-key recovery retains the original request and binding; current management authority is rechecked."}
		out.Documentation = "docs/project-lifecycle.md"
	case "projects repository-set":
		out.Usage += " --repository OWNER/REPO --key KEY"
		out.Required = []string{"--repository OWNER/REPO", "--key KEY"}
		out.Semantics = append(out.Semantics, "Project manager; verifies the updated name belongs to the same GitHub repository ID. Changes only the bound project; no review request. Archives cannot be changed.")
		out.Documentation = "docs/project-lifecycle.md"
	case "credentials list":
		out.Usage += " [--cursor CURSOR [--credential-id ID]]"
		out.Optional = []string{"--cursor CURSOR", "--credential-id ID"}
		out.Semantics = []string{"Project managers can list up to 32 active grants per page, including on archived projects. Pass the page cursor alone for the next grants, or pass one row’s other_projects_cursor and --credential-id for more shared projects. Cursors require the same manager credential and project."}
		out.Documentation = "docs/project-lifecycle.md"
	case "credentials label":
		out.Usage += " CREDENTIAL_ID (--label TEXT | --clear) --key KEY"
		out.Required = []string{"CREDENTIAL_ID", "exactly one --label TEXT (1-80 UTF-8 bytes) or --clear", "--key KEY"}
		out.Semantics = append(out.Semantics, "Project manager; set or explicitly clear an existing granted credential's instance-wide display label. The label grants no access. Archived projects cannot be changed. A fresh key that requests the current label returns unchanged.")
		out.Documentation = "docs/project-lifecycle.md"
	case "credentials add":
		out.Usage += " CREDENTIAL_ID --permission P... [--worker ID]... --key KEY"
		out.Required = []string{"CREDENTIAL_ID", "--permission (repeat for unique read/write/manage)", "--key KEY"}
		out.Optional = []string{"--worker ID (repeat for up to 16 connector workers or use '*' alone)"}
		out.Semantics = append(out.Semantics, "Grant an existing credential access to the selected project. Name workers for a connector. For a personal login with read and write, confirm every worker with --worker '*'. Otherwise omit --worker. Keep the existing token.")
		out.Documentation = "docs/project-lifecycle.md"
	case "credentials grant":
		out.Usage += " (--token-sha256 HASH | --credential-file PATH) (--permission read [--permission write] | --permission manage) [--connector-worker ID | --any-worker] --key KEY"
		out.Optional = []string{"--connector-worker ID (bind a connector to one active worker)", "--any-worker (explicitly allow all workers for a personal writer)"}
		out.Required = []string{"exactly one --token-sha256 (64 lowercase hex) or --credential-file (existing private absolute path)", "--permission (repeat for unique read/write/manage)", "--key KEY"}
		out.Semantics = append(out.Semantics, "Project manager; create one distinct non-admin project credential grant. Only a SHA-256 digest is sent. An explicitly selected owner-private credential file is hashed locally; use a high-entropy token of 32-256 printable nonspace ASCII bytes after surrounding whitespace is trimmed. No raw token is accepted as an argument or printed. A read and write grant requires --connector-worker or --any-worker. manage implies read/write. Use add for access to another project and update for an existing grant.")
		out.Documentation = "docs/local-api.md"
	case "credentials revoke":
		out.Usage += " CREDENTIAL_ID --key KEY"
		out.Required = []string{"CREDENTIAL_ID", "--key KEY"}
		out.Semantics = append(out.Semantics, "Project manager; revoke only this project's grant. Other-project grants remain. No credential secret is read or printed.")
		out.Documentation = "docs/local-api.md"
	case "credentials update":
		out.Usage += " CREDENTIAL_ID --file PERMISSIONS_JSON --key KEY"
		out.Required = []string{"CREDENTIAL_ID", "--file (owner-private absolute JSON path)", "--key KEY"}
		out.FileExample = map[string]any{"expected_permissions": []string{"read", "write"}, "permissions": []string{"read", "write", "manage"}}
		out.Semantics = append(out.Semantics, "Project manager; exact permission-set guard on one active non-admin credential's grant. Preserves credential, token, principal and worker binding. Changes no other project. manage implies read/write.")
		out.Documentation = "docs/local-api.md"
	default:
		return operationHelpResponse{}, false
	}
	return out, true
}
