package cli

import "github.com/FireController-FireDevOps/FireController/internal/client"

func ownerManagementHelp(operation string) (operationHelpResponse, bool) {
	out := operationHelpResponse{Usage: "<bound launcher> " + operation, Required: []string{}, Optional: []string{}, Semantics: []string{"Uses only the selected project and acting worker. Management capability never grants permission to merge or request unauthorized provider work.", "For mutations, retain the exact request, binding and explicit key after an unknown outcome; no automatic retry."}, Documentation: "docs/review-execution.md"}
	switch operation {
	case "reviews operation-control":
		out.Usage += " OPERATION_ID --action pause|resume|cancel|abandon_reply_wait --expect-revision N --key KEY"
		out.Required = []string{"OPERATION_ID", "--action pause|resume|cancel|abandon_reply_wait", "--expect-revision N", "--key KEY"}
		out.Example = "<bound launcher> reviews operation-control review_operation_0123456789abcdef0123456789abcdef --action pause --expect-revision 3 --key pause-request"
		out.Semantics = []string{"Project writer: abandon_reply_wait ends the automatic CodeRabbit reply recheck of a held hosted_allowance_reply_pending operation so one fresh request can post a new query; it keeps the operation and revision unchanged. The other actions control only a queued, undispatched operation. Read reviews operation for current revision and wait metadata. Pause retains the automatic retry deadline; resume allows the same operation to retry when due. Cancel withdraws only this undispatched intent, never a provider request.", "No change to grants, taper, findings or project pause. Preserve exact request and key after unknown outcome. Posting, active or uncertain provider work cannot be controlled here. Pause/resume cannot edit head or out-of-order intent. An authorized comparison/order change requires successful queued-only cancellation, then a fresh current-head/configuration request/key after any known cooldown; its timer is not transferred. The out-of-order flag bypasses predecessor dependencies, not earlier queued review priority. A held target_changed is terminal; qualify the intended current open head and use a fresh authorized request/key, respecting known cooldowns."}

	case "credentials help":
		out.Optional = []string{"credentials list --help", "credentials grant --help", "credentials add --help", "credentials label --help", "credentials update --help", "credentials revoke --help"}
		out.Semantics = []string{"Project-manager access changes use this bound project. Grant accepts only a digest or local private credential-file reference; update preserves an existing binding under an exact permission-set guard. No raw token arguments or instance administration."}
		out.Documentation = "docs/local-api.md"
	case "reviews policy":
		out.Usage += " [--effective]"
		out.Optional = []string{"--effective (also read the round defaults in force, including size tiers)"}
		out.Documentation = "docs/review-controls.md"
		out.Semantics = []string{"Read the current configured project review requirements and policy revision. No provider work or source refresh. Change them with fc settings set settings.review.required_channels, max_files, block_on_incoming_findings, round_defaults or round_size_tiers."}
	case "reviews execution-configure":
		out.Usage += " --file CONFIG_JSON --key KEY"
		out.Required = []string{"--file (owner-private absolute JSON path)", "--key KEY"}
		out.FileExample = map[string]any{"expected_revision": 1, "capability_id": "configured-capability", "mode": "stacked", "queue": []int{42}, "channels": []string{"cli", "hosted"}, "paused": false}
		out.Semantics = append(out.Semantics, "Project writer; sets up review execution or changes its capability and queue. Mode, channels, paused and queue sorting are settings (fc settings set settings.review.mode and so on); on a configured project this refuses to change them, so send their current values. queue may be an explicit empty array. Preserve the current capability_id; capability installation and initial binding are instance-owned. Existing limits/history remain; this requests no review.")
	case "reviews attempt-settle":
		out.Usage += " ATTEMPT_ID --file SETTLEMENT_JSON --key KEY"
		out.Required = []string{"ATTEMPT_ID", "--file (owner-private absolute JSON path)", "--key KEY"}
		out.FileExample = map[string]any{"expected_revision": 4, "expected_repository_id": 123, "expected_head_sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "expected_external_id": "123456789", "external_action_stopped": false, "reason": "Explicitly abandon this confirmed issued pending Hosted request without claiming it stopped.", "evidence_reference": "private-operator-decision-reference"}
		out.Semantics = append(out.Semantics, "Project writer; eligible issued Hosted attempts and retained partial CLI results only. Read reviews operation OPERATION_ID for attempt_id and settlement_target; use its attempt_revision, not the operation revision, for expected_revision. Those guard facts do not prove eligibility or termination. external_action_stopped:true asserts independently verified external termination; false explicitly abandons only a confirmed issued pending Hosted request without claiming termination. The server checks eligibility. Local settlement does not stop a provider, automatically retry or award completion credit. Preserve original history and trigger identity for late-result pickup.")
		out.Documentation = "docs/hosted-settlement.md"
	case "reviews hosted-recover":
		out.Usage += " ATTEMPT_ID --file RECOVERY_JSON --key KEY"
		out.Required = []string{"ATTEMPT_ID", "--file (owner-private absolute JSON path)", "--key KEY"}
		out.Semantics = []string{"Project writer. Recover the original result from a retained Hosted capture after an audited incomplete release. Read reviews operation OPERATION_ID and save its hosted_recovery_target as the request JSON. The server validates the retained capture and current ownership. No new provider request or automatic round credit. Retain the same key and inputs after an unknown outcome."}
		out.Documentation = "docs/review-execution.md#explicit-recovery-of-a-released-hosted-result"
	case "reviews hosted-release":
		out.Usage += " ATTEMPT_ID --file RELEASE_JSON --key KEY"
		out.Required = []string{"ATTEMPT_ID", "--file (owner-private absolute JSON path)", "--key KEY"}
		out.FileExample = map[string]any{"expected_revision": 7, "operation_id": "review_operation_00000000000000000000000000000000", "reason": "The capture cannot be decoded and the PR was reworked; findings will come from the next Hosted review."}
		out.Semantics = []string{"Project writer. Release the lane hold of a finished Hosted review that could not be imported (failed / hosted_finished_incomplete), without recovering it. Recover it with reviews hosted-recover instead whenever operation read shows a hosted_recovery_target that decodes. Use the attempt revision as expected_revision. The reason is kept; the findings stay unread. Retain the same key and inputs after an unknown outcome."}
		out.Documentation = "docs/review-execution.md#unread-hosted-reviews-hold-their-lane"
	case "reviews ci-pass":
		out.Usage += " --file PASS_JSON --key KEY"
		out.Required = []string{"--file (owner-private absolute JSON path)", "--key KEY"}
		out.FileExample = map[string]any{"pull_number": 42, "head_sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "reason": "FireController refuses GitHub's reply. I opened the PR's checks on GitHub: Test and Lint passed on this commit."}
		out.Semantics = []string{"Project coordinator only. Lets the merge gate pass one PR at one exact commit while FireController cannot read its CI. First check on GitHub that every required check passed on that commit, and say so in the reason. CI that can be read still decides: a failed, running or missing check holds the PR. Reviews still count, and a new commit needs a new pass. The gate posts on its next pass, within about 3 minutes. The health operators are told each time, on their phone too."}
		out.Documentation = "docs/github-merge-gate.md#when-ci-cannot-be-read"
	case "reviews record-holds":
		out.Usage += " [PULL_NUMBER]"
		out.Optional = []string{"PULL_NUMBER (only that PR and the project's settings)"}
		out.Semantics = []string{"Lists what FireController holds back because a saved review record can't be read, with the choices and what each one does. An item with settles_by_itself needs nobody. No provider work."}
		out.Documentation = "docs/review-scheduling.md#when-a-saved-record-cannot-be-read"
	case "reviews record-fix":
		out.Usage += " --file FIX_JSON --key KEY"
		out.Required = []string{"--file (owner-private absolute JSON path)", "--key KEY"}
		out.FileExample = map[string]any{"pull_number": 42, "token": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "action": "set_reviews_left", "reviews_left": 2, "reason": "The PR still needs two reviews; its own count was lost."}
		out.Semantics = []string{"Project coordinator or project manager. Takes one choice that reviews record-holds lists; copy its pull_number, token and action. reviews_left (0 to 1000) goes with set_reviews_left only. The reason, who chose and the damaged record are kept. It is refused when the record has changed since."}
		out.Documentation = "docs/review-scheduling.md#when-a-saved-record-cannot-be-read"
	case "workers retirement", "workers retire":
		out.Usage += " WORKER_ID"
		out.Required = []string{"WORKER_ID"}
		out.Semantics = []string{"Retirement preserves historical worker references. Unfinished assigned jobs and pending direct or assigned-job notes block it. Pending messages move to the acting worker, or to the project coordinator when there is no acting worker."}
		if operation == "workers retire" {
			out.Usage += " --key KEY"
			out.Required = append(out.Required, "--key KEY")
			out.Semantics = append(out.Semantics, "Project writer; atomic blocker checks run again at retirement. Retain the exact request/key after an uncertain result; no automatic retry.",
				"The PC wake helper archives an unshared local Codex chat in the app with host wakes enabled. Restoring the worker with the same claim brings back chats the helper archived. For other wake locations a different active coordinator gets a notice.")
		} else {
			out.Semantics = append(out.Semantics, "Read-only preview reports exact counts and up to 20 IDs each for unfinished jobs, pending notes and messages to forward.")
		}
		out.Documentation = "docs/worker-retirement.md"
	case "workers type-set":
		out.Usage += " WORKER_ID --expect-type untyped|temporary|permanent --worker-type temporary|permanent --key KEY"
		out.Required = []string{"WORKER_ID", "--expect-type untyped|temporary|permanent", "--worker-type temporary|permanent", "--key KEY"}
		out.Documentation = "docs/worker-retirement.md"
	case "workers rename":
		out.Usage += " WORKER_ID --expect-name OLD --name NEW --key KEY"
		out.Required = []string{"WORKER_ID", "--expect-name OLD (the current name; a mismatch is refused)", "--name NEW (1-200 UTF-8 bytes, no surrounding whitespace, free in this project)", "--key KEY"}
		out.Semantics = append(out.Semantics, "Project writer; changes only the name. The worker keeps its ID, jobs, messages and credentials.")
		out.Documentation = "docs/local-api.md"
	case "workers startup-receipt":
		out.Usage += " LAUNCH_ID --key KEY"
		out.Required = []string{"LAUNCH_ID", "--key KEY"}
		out.Semantics = []string{"Confirm startup as the spawned worker after claiming this session's wake location on the launch host."}
		out.Documentation = "docs/worker-wake.md#spawn-a-worker"
	case "workers spawn":
		out.Usage += " --key KEY --name NAME --worker-type temporary|permanent --role-brief TEXT --host HOST --kind codex|claude --model MODEL --effort EFFORT (--job JOB_ID --expect-revision N | --title TITLE --brief TEXT)"
		out.Required = []string{"--key KEY", "--name NAME", "--worker-type temporary|permanent", "--role-brief TEXT or --role-brief-file PATH", "--host HOST", "--kind codex|claude", "--model MODEL (no default; passed to the runtime as given)", "--effort EFFORT (no default; not_applicable for a model without effort levels)", "--job JOB_ID and --expect-revision N, or --title TITLE and --brief TEXT (or --brief-file PATH)", "--permission-mode MODE (Claude Code only)"}
		out.Optional = []string{"--extra-instructions TEXT or --extra-instructions-file PATH", "--show-visitors true|false (with --title)"}
		out.Semantics = []string{"Choose by task difficulty first. Compare remaining usage, age and reset times on the host with health computers.", "Project writer. Atomically provision the worker and job on this project and queue a chat on an opted-in host.", "--show-visitors: " + client.ShowVisitorsHint, "Replay the original arguments and key to read the latest launch state and chat ID."}
		out.Documentation = "docs/worker-wake.md#spawn-a-worker"

	case "workers create":
		out.Usage += " --name TEXT --worker-type temporary|permanent --key KEY"
		out.Required = []string{"--name TEXT (1-200 UTF-8 bytes, no surrounding whitespace)", "--worker-type temporary|permanent", "--key KEY"}
		out.Semantics = append(out.Semantics, "Project writer; create one named worker. Does not change the acting worker, create credentials or start an agent.")
		out.Documentation = "docs/local-api.md"
	case "credentials grant":
		out.Usage += " (--token-sha256 HASH | --credential-file PATH) (--permission read [--permission write] | --permission manage) [--connector-worker WORKER_ID | --any-worker] --key KEY"
		out.Required = []string{"exactly one --token-sha256 (64 lowercase hex) or --credential-file (existing private absolute path)", "--permission (repeat for unique read/write/manage)", "--key KEY"}
		out.Optional = []string{"--connector-worker WORKER_ID (the one worker this login acts as; needed for read and write)", "--any-worker (let a read and write login act as every worker instead)"}
		out.Semantics = append(out.Semantics, "Project manager; create one distinct non-admin project credential grant. Only a SHA-256 digest is sent. An explicitly selected owner-private credential file is hashed locally; use a high-entropy token of 32-256 printable nonspace ASCII bytes after surrounding whitespace is trimmed. No raw token is accepted as an argument or printed. manage implies read/write. Manage also lets it give others access, and archive or delete this project. Existing credentials use update instead.")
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
		out.Semantics = append(out.Semantics, "Project manager; exact permission-set guard on one active non-admin credential's grant. Preserves credential, token, principal and worker binding. Giving a read-only login read and write also needs \"connector_worker_id\" (the one worker it then acts as) or \"any_worker\": true in the file, unless it already names its workers. Changes no other project. manage implies read/write. Manage also lets it give others access, and archive or delete this project.")
		out.Documentation = "docs/local-api.md"
	default:
		return operationHelpResponse{}, false
	}
	switch operation {
	case "workers create", "workers retire", "workers rename", "workers type-set", "credentials grant", "credentials revoke", "credentials update", "reviews execution-configure":
		out.Optional = append(out.Optional, "--project PROJECT_ID (another project your credential manages, such as one just created; no acting worker is sent)")
	}
	return out, true
}
