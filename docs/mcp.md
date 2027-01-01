# Local MCP Tools

The [instance health tools](instance-health.md#api-and-clients) expose scoped issue reads, reports, settings and operator actions.

## Implemented boundary

`fcmcp` exposes the tools listed below over local stdio using the official [Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk), pinned to v1.9.1. Tools call the shared typed HTTP client. The service owns authentication, project scope, permission checks, cursors and storage; the adapter never shells out to `fc`; explicit review requests authorize service-owned background provider work. Both CLI and MCP job/message and review-evidence mutations use the same typed client and API. Use `job_read` for current job progress, `job_progress_history` for a bounded history page, and `job_update` with its `progress` object to write progress. [Legacy checkpoint reads and receipt recovery](job-checkpoints.md) remain explicit HTTP operations. The [quiet message wait](message-wait.md) owns a persistent incoming stream for one bounded call. Remote MCP and automatic chat wakeups remain unimplemented.

[Worker pause](worker-pause.md) is explicit coordination state and does not stop agents or change jobs, focus, messages or review execution.

[Job detail](job-context.md) returns current state and one bounded page of pending job-note previews. Read worker inbox, primary job and pause separately.

[Deferred notes](notes.md) own reminder/source scope, explicit consumption, compact previews and immutable revisions. Separate note tools read full bodies or continue preview pages without changing what job detail includes. No note operation performs provider work.

Execution tool arguments and recovery are owned by [review execution](review-execution.md#bound-execution-tools).

## Configure one agent binding

Build with `make build`. Configure the host to launch this command with this agent's private profile:

```sh
/path/to/bin/fcmcp --profiles-file /private/profiles.json --profile project-builder
```

A repeatable process `FC_PROFILE` can replace the profile argument. The default profile file and credential-reference rules match the [CLI](development.md#private-profile-file). This connection keeps its startup instance/project/worker binding. There is no per-tool profile selector or workspace-wide current worker. Different grants or agent identities use separately bound processes/connections. Restart explicitly to select another binding.

Startup validates configuration without opening the credential or contacting the service. Initialization, discovery and local `context` also need no credential or network. Service calls reload the selected protected credential and reverify the expected instance while reusing only their SDK session's transport connections. The [client recovery contract](agent-client.md#connection-reuse-and-bootstrap-recovery) gives identity bootstrap up to ten seconds and ordinary operations their own five-second limit within a fifteen-second call budget. For `review_start`, `review_selection_read`, `review_request`, `review_operation_read`, `review_source_refresh`, `review_checkpoint_publish` and `review_checkpoint_recover`, the operation budget is five seconds for selected waits of 0–2 seconds, otherwise the selected wait plus five seconds. The total dispatch budget adds ten seconds for identity setup. Remote long-wait admission for these operations uses the operation budget (with a fifteen-second floor), not the setup allowance. Quiet message waits use their own selected wait plus five-second response budget and ten-second setup allowance. These waits do not change other operations' deadlines. Set a separate host deadline for [longer CI waits](#tools-and-output). Argument validation precedes credential and network access.

## Tools and output

| Tool | Input and result |
| --- | --- |
| `review_round_adoption_preview` | Project management or instance administration, and a valid project worker; required document. Preview the native [round-adoption document](review-round-controls.md#carried-rule-adoption) against its original-source and current revision guards; no live reviews are requested. |
| `review_round_adoption_apply` | Project management or instance administration, and a valid project worker; required document/preview_sha256/idempotency_key. Apply the exact previewed [round-adoption document](review-round-controls.md#carried-rule-adoption). Preserves retained attribution and accounting rules; tooling access is not review authorization. |
| `review_obligations_list` | Project read access; optional pull_number/status/limit/cursor, with status open or resolved. Read one compact [carried-obligation](adoption-obligations.md#bound-commands-and-authority) page. Full bodies require review_obligation_read. |
| `review_obligation_read` | Project read access; required obligation_id. Read one retained carried obligation and original evidence, without marking it resolved; see [carried-obligation reads](adoption-obligations.md#bound-commands-and-authority). |
| `review_obligation_retarget` | Project write access and valid project worker; required obligation_id/expected_revision/target_pull_number/reason/idempotency_key. Move an open carried route to one receiving PR; target_pull_number zero means unassigned backlog. Preserves original provenance and source scope; does not resolve work or grant review credit. See [route receivers](adoption-obligations.md#current-receivers-of-carried-routes). |
| `review_obligations_import_preview` | Project management or instance administration, and a valid project worker; required document. Preview one strict native [carried-obligation batch](adoption-obligations.md#bound-commands-and-authority), preserving original evidence and provenance; no application or new review. |
| `review_obligations_import_apply` | Project management or instance administration, and a valid project worker; required document/preview_sha256/idempotency_key. Apply the exact previewed [carried-obligation batch](adoption-obligations.md#bound-commands-and-authority). Existing source conflicts and evidence requirements remain enforced. |
| `review_obligation_resolve` | Project write access and valid project worker; required obligation_id/document/idempotency_key. Resolve one carried obligation using the native {expected_revision,reason,evidence} document. Requires an evidence-backed [resolution](adoption-obligations.md#bound-commands-and-authority); grants no review credit. |
| `context` | No fields; configured local identity, without service verification. |
| `review_policy_read` | Read current policy including paused_channels. |
| `review_policy_configure` | Complete policy replacement with expected_revision, paused_channels and explicit idempotency_key. |
| `review_execution_configure` | Guarded existing capability/configuration replacement with nonempty queue and explicit key. |
| `worker_create` | Create a named worker using an explicit key. |
| `worker_retirement_read` | Read bounded unfinished-job, pending-note and incoming-message blockers. |
| `worker_retire` | Guarded one-way retirement; explicit worker_id and key. |
| `project_create` | Register a repository with a name, explicit key and optional first worker. |
| `project_list` | List authorized projects. Repeat the archive filter with the cursor. |
| `project_archive` | Archive a project with an explicit key. |
| `project_delete` | [Permanently delete](project-lifecycle.md#delete) a project after confirming its handle. |
| `project_restore` | Restore an archived project with an explicit key. |
| `project_credentials_list` | Read one [grant or shared project page](project-lifecycle.md#adding-an-existing-login-or-connector). |
| `project_credential_add` | Add an existing credential with its ID, permissions and explicit key. |
| `project_credential_label` | Set a display label or send an empty label to clear it. Requires an explicit key. |
| `project_credential_grant` | Grant scoped permissions to a distinct credential digest. Pass `connector_worker_id` to bind a connector to one active worker. Requires an explicit key. |
| `project_credential_update` | Full expected_permissions/permissions CAS for credential_id and explicit key. |
| `project_credential_revoke` | Revoke only this project grant for credential_id and explicit key. |
| `project_repository_set` | Project management; required repository (new OWNER/NAME) and idempotency_key. Record a GitHub rename or transfer only when the immutable repository ID matches; retain the exact request and key after an unknown outcome. |
| `presentation_replace` | Apply a strict native presentation document and key. |
| `presentation_history` | One bounded retained history page. |
| `presentation_revision_read` | Read one retained revision. |
| `publication_configuration_read` | Read selected public publication configuration; requires project management or instance administration. |
| `publication_preview` | Preview a complete native publication document without publishing; requires project management or instance administration. |
| `publication_apply` | Apply exact native document, preview_sha256 and key; requires project management or instance administration. |
| `publication_unpublish` | Disable publication using expected_revision and key; requires project management or instance administration. |
| `review_import_preview` | Project management or instance administration; preview a complete native [review import](review-import.md#selected-sources-and-destination). |
| `review_import_apply` | Project management or instance administration; apply exact native [review import](review-import.md#selected-sources-and-destination), preview_sha256 and key. |
| `review_transfer_preview` | Project management or instance administration; preview a bounded native [review-history transfer](review-import.md#additive-mixed-producer-transfer). |
| `review_transfer_apply` | Project management or instance administration; apply exact native [review-history transfer](review-import.md#additive-mixed-producer-transfer), preview_sha256 and key. |
| `presentation_read` | Explicit bound-project appearance snapshot and project-metadata watermark; no provider work or mutation. |
| `doctor` | Returns the verified identity, current pause and role brief when available. Keep the output private. |
| `workers_list` | Optional limit/cursor/include_retired; one compact active or explicitly historical worker page. |
| `worker_role_read` | Optional worker_id; read exact revision and role brief. |
| `worker_role_replace` | Expected revision, body, explicit idempotency key and optional worker_id. Context only, never authorization. |
| `project_roles_list` | Current bounded project role roster. |
| `project_role_set` | Role, expected revision, exact active worker ID or empty vacancy, explicit key. |
| `project_role_history` | Role and optional limit/cursor; one retained newest-first page. |
| `worker_pause_read` | Optional worker_id selects a same-project worker’s explicit pause, reason and independent revision. |
| `worker_wake_location_read` | No fields; read only the [bound worker’s own Codex chat enrollment](worker-wake.md). |
| `fleet_wake_report` | Optional `hours` (1-168), `limit` (1-100), `worker_id`; bounded [retained wake cause report](worker-wake.md). Peer attention and destinations require project management; delivery counts and timing are unknown. |
| `worker_pause_history` | Optional worker_id, limit and cursor for one newest-first pause history page. |
| `jobs_list` | Optional worker_id/status/limit/cursor; one compact job page. |
| `jobs_assigned` | Optional status/limit/cursor; one compact page assigned to the bound worker. |
| `job_read` | Required job_id; current brief/progress, remaining checklist and counts, blockers, and pending exact-job notes. |
| `job_status_read` | Required job_id; compact current progress, next and blocker previews without private brief or history. |
| `job_summary_read` | Required job_id; independently authored summary, revision zero and empty prose when absent; never copies private brief. |
| `job_revision_read` | Read one retained revision by job_id and revision, including the standing brief at that time. |
| `job_history` | Required `job_id`; bounded history page with optional `limit`/`cursor`, or one exact retained `revision`. See [Explicit history reads](job-state.md#explicit-history-reads). |
| `job_primary_read` | Optional worker_id selects a same-project worker’s primary job and independent focus revision. |
| `job_primary_history` | Optional worker_id, limit and cursor for one focus history page. |
| `job_progress_history` | Required job_id and optional limit/cursor; one explicit unified progress archive page. |
| `job_checklist_read` | Required job_id; current ordered checklist, its independent checklist revision and current job revision. |
| `job_checklist_history` | Required job_id and optional limit/cursor; one newest-first full checklist revision page. |
| `map_entry_list` | Optional kind/archived/limit/cursor; one compact map page, no phases or descriptions. |
| `map_editorial_read` | Optional limit/cursor; one complete active-entry page in position/ID order, default five and maximum ten; use only its editorial cursor. |
| `map_entry_read` | Required entry_id; one complete current workstream, return point or section. |
| `map_entry_history` | Required entry_id and optional limit/cursor; compact newest-first revision summaries. |
| `map_entry_revision_read` | Required entry_id/revision; one complete immutable editorial snapshot. |
| `map_entry_create` | Required idempotency_key/entry; create one bounded workstream, return point or section. |
| `map_entry_update` | Required idempotency key, entry ID, expected revision and selected changes. Omitted fields are preserved. |
| `map_entry_replace` | Required idempotency_key/entry_id/expected_revision/entry; full guarded replacement, preserving retained phase IDs; include the current position to keep it. |
| `job_workstream_read` | Required job_id; independent association revision and captured-at-association title. |
| `job_workstream_replace` | Required idempotency_key/job_id/expected_revision/workstream_id; select a scoped active workstream or explicitly clear with empty text. |
| `job_workstream_history` | Required job_id and optional limit/cursor; one compact captured-association history page. |
| `note_read` | Required note_id; one full current note. |
| `note_list` | Optional worker_id/all_workers/direct_only/job_id/phase/kind/status/limit/cursor; compact notes for the bound worker and its currently assigned jobs by default. An explicit `job_id` selects that exact job instead of the worker or assignment default. |
| `note_history` | Required note_id and optional limit/cursor; one compact revision page. |
| `note_revision_read` | Required note_id/revision; one full immutable note revision. |
| `page_picture` | Fixed page kind, ID for item pages, optional size desktop or phone. Returns a view-only picture and visible words. Requires [daemon startup enablement](page-pictures.md). |
| `health_issues_list` | Bounded open or recent instance health issues for instance administrators and authorized operators or managers in the operations home. |
| `health_issue_read` | Read one visible issue by ID. |
| `health_issue_resolve` | Resolve one visible issue with a note and key. |
| `health_settings_read` | Read the operations home, selected operators and push configuration status. |
| `health_settings_replace` | Instance administrator replaces the operations home and its operators. |
| `health_test_push` | Send a real test notification to the configured topic, at most one attempt per minute per daemon process. |
| `health_issue_report` | Open or resolve a worker wake problem or a controller fault in the bound project. |
| `inbox_message_read` | Required message_id; one immutable full message without receipt mutation. |
| `inbox_delivery_read` | Required message_id; selected recipient receipt and independent workflow state without mutation. |
| `outbox_list` | Optional limit/cursor/newest/unread/unacknowledged; one sent-message page for the bound worker. |
| `inbox_list` | Optional unread/unacknowledged/limit/cursor/worker_id/attention; selected recipient compact preview page without changing acting identity. `attention=true` includes recorded Controller subjects, including review-round subjects. This tool has no separate `attention_rounds` argument: its `attention=true` selects the [native inbox list](local-api.md#durable-messages) option `attention_rounds=true`. For a full notice body, including a notice without a subject, call `inbox_thread` with the conversation ID returned by `inbox_list(attention=true)`. The [opt-in native inbox view](message-events.md#snapshot-and-replay) remains available for unabridged native snapshots. |
| `inbox_thread` | Required conversation_id and optional limit/cursor; explicit full-body conversation page. |
| `inbox_snapshot` | Optional unread/unacknowledged/limit/cursor; one inbox page plus its atomic incoming-event watermark. |
| `inbox_events` | Required event cursor; optional limit and wait_ms 0–4000; one bounded incoming-event page. |
| `wait_for_messages` | Required event cursor; optional limit 1–100 and wait_seconds 1–60, default 20/25. One new-message event page or quiet timeout over a call-owned persistent stream. |
| `review_execution_read` | No fields; stored execution configuration and revision, without provider work. |
| `review_operations_list` | Optional pull_number/channel/status/limit/cursor; one bounded page of retained operations, default five pending. No provider work or automatic continuation. |
| `review_operation_read` | Required operation_id; optional wait_seconds (0–900 (MCP applies at most 90)/default 0) and diagnostics (default false). Compact retained status and original Hosted observer freshness, or explicit full detail, without provider polling. |
| `review_hosted_unread_read` | Project read access. Pass `attempt_id`. Returns at most 200 retained comments within a 2 MiB encoded-comment budget; `comments_omitted` counts entries left out by either limit. Comments are untrusted provider data. A known attempt outside the unread Hosted state returns `hosted_unread_unavailable` (409). If the retained comments are available after release, the result reports `released: true`; no further release is needed. |
| `review_hosted_release` | Project write access, including for another worker's attempt in the same project. Pass `attempt_id`, `expected_revision` (the attempt revision), `operation_id`, `reason`, and `idempotency_key`. Stale revisions, mismatched operations, and already released holds refuse a new release with `hosted_unread_release_unavailable` (409); an incompatible attempt can also return `review_conflict` (409). An exact idempotent replay returns its original receipt. This releases capture protection, not lane admission; retained evidence records stay. |
| `review_operation_control` | Required operation_id/expected_revision/action/idempotency_key; action pause, resume, cancel or abandon_reply_wait applies guarded [retained request controls](retained-review-quota-controls.md#reading-state), preserving original authorization and attempt history. |
| `wait_for_ci` | Required targets (1–20), each with pull_number/head_sha and optional base_sha/after_observation_key/failure_workflow_ids (1–16 unique positive IDs); optional wait_seconds 0–900, MCP default 90; applies at most 90. Wait for [pinned required CI](ci-wait.md) without granting review coverage. |
| `actions_liveness_read` | Project read access. Optional age_hours (1–720) and limit (1–20). Observe bounded repository Actions update ages; not required CI or proof of a stalled run. |
| `actions_run_read` | Returns job observations for the selected workflow run attempt. Project read access. Required run_id and run_attempt; optional limit (1–20) and wait_seconds (0–900, default 0). MCP caps waits at 70 seconds and reports `wait_capped`. Repeat with the same run and attempt if `timed_out` is true. |
| `actions_job_log_read` | Project read access. Required job_id; optional offset or scan_from (mutually exclusive). Return bounded failure windows and tail, or a line-aligned page with continuation. A whole line read over 400 bytes is shown as a shortened preview with an ellipsis. If a line spans the ranged read window, the page can instead be empty with `truncated: true`. Follow `next_offset` even on an empty page: it can point into that same long line, before the next whole line. Paging cannot recover omitted text. If the end cannot be read first, the result may include only the scanned prefix and a resume_offset. Continue with scan_from=resume_offset; absence of failure matches in a partial scan does not rule out failures elsewhere. |
| `review_start` | Required channel/idempotency_key; optional expected_pull_number, expected_configuration_revision and wait_seconds (0–900 (MCP applies at most 90)/default 2) select at most one ordinary child. |
| `review_selection_read` | Required selection_id; optional wait_seconds (0–900 (MCP applies at most 90)/default 0) follows the original selection and linked operation without new work. |
| `review_request` | Required idempotency_key/expected_configuration_revision/pull_number/channel/head_sha; optional allow_out_of_order and override_file_limit (boolean/default false) each [skip one check](review-execution.md#requests-that-skip-one-check) for that request; optional wait_seconds (0–900 (MCP applies at most 90)/default 2) returns terminal state or a compact pending receipt authorizing background provider work. |
| `review_source_refresh` | Required idempotency_key/expected_configuration_revision/pull_number/head_sha; optional wait_seconds (default 2, range 0–60), include_ci (default false) and include_readiness (default false). Returns a completed or held outcome within the wait, otherwise an operation receipt; schedules selected source/CI reads, never a review. |
| `review_source_refresh_read` | Required refresh_id; stored operation and observed comparison, no provider calls. |
| `review_source_ci_assess` | Required pull_number; optional diagnostics boolean adds bounded selected check/status identities. Compact retained required-CI facts and local applicability by default; no provider work or merge-readiness claim. See [CI diagnostics](review-ci.md#stored-assessment). |
| `review_source_policy_assess` | Required pull_number; current local policy against the last completed source observation, with its age; no CI or merge-readiness claim. |
| `review_policy_assess` | Required evidence_id; current local policy against that retained captured comparison; no source refresh, CI or merge-readiness claim. |
| `review_evidence_read` | Required evidence_id; explicit full retained native capture and parsed findings, excluding raw diagnostics. |
| `review_activity_read` | Optional hours or paired since/until, timezone, pull_number. Counts current retained completed results and reports separate attempt diagnostics; no provider request or review credit. |
| `review_lane_diagnostic` | Required cli/hosted channel. Reports the retained source frame and local lane facts; never refreshes source or admits a review. |
| `review_selection_decision_history` | Required cli/hosted channel, optional before sequence and limit. Pages retained local selections; no provider or queue mutations. |
| `review_deferred_list` | Optional pull_number/limit/cursor; lists current deferred findings for this project, newest decision first. Selects one PR as source or routed receiver when pull_number is supplied. Provider-free read; no decision or fix is written. |
| `review_adjudication_read` | Required evidence_id; current guarded decisions and fix references without repeating finding text. |
| `review_finding_decide` | Required idempotency_key/evidence_id/expected_revision/finding/disposition/reason; completed adjudication result. |
| `review_finding_fix` | Required idempotency_key/evidence_id/expected_revision/finding/expected_sha/fix_sha/proof_note; completed fix-reference result. |
| `review_source_finalize` | Required idempotency_key/evidence_id/expected_revision; completed source-count finalization result. |
| `review_finding_route` | Required idempotency_key/evidence_id/expected_revision/finding/target_pull_number/reason; optional expected_route_revision; compact route/source revision result. |
| `review_route_read` | Required route_id; explicit route detail with its one original source finding. |
| `review_routes_list` | Required pull_number; optional limit/cursor; compact incoming routes in the bound project. |
| `review_route_decide` | Required idempotency_key/route_id/expected_revision/disposition/reason; independent receiving decision. |
| `review_route_fix` | Required idempotency_key/route_id/expected_revision/expected_sha/fix_sha/proof_note; guarded receiving fix reference. |
| `review_rounds_read` | Required pull_number/channel; compact native per-PR/channel grant, limits, cumulative consumed and clean counts, taper and closure. No provider work. |
| `review_rounds_configure` | Required idempotency_key/pull_number/channel/expected_revision/action; grant requires minimum/maximum, taper requires taper, and close omits allocation fields. Project-write permission; original-key replay does not buy another round. See [round controls](review-round-controls.md). |
| `review_queue` | Optional limit/cursor; stored queue, default five PRs. |
| `review_queue_edit` | Project management or instance administration; native `document` plus `idempotency_key`; selected metadata, explicit retirement/reactivation and relative ordering through [bounded queue edits](review-workspace.md#selected-queue-edits). No provider work or automatic retry. |
| `review_queue_add` | Project writer. Enroll a PR and apply optional initial round settings in one transaction. Taper requires an existing or newly initialized control for that channel. |
| `review_queue_move` | Project writer. Move an enrolled PR to a specified destination. |
| `review_queue_remove` | Project writer. Remove and explicitly retire a defunct or superseded PR. |
| `review_queue_restore` | Project writer. Reenroll an explicitly retired PR and preserve its history. |
| `review_queue_reorder` | Project writer. Reorder selected enrolled PRs in their existing slots. |
| `review_pull` | Required pull_number, optional snapshot; compact PR summary with latest attempts per channel. |
| `review_attempts` | Required pull_number, optional snapshot/limit/cursor; default five newest-first attempts with original producer and explicit continuation. |
| `review_runs` | Required pull_number, optional snapshot/limit/cursor; default five stored run summaries. |
| `review_run` | Required run_id, optional snapshot; explicit full findings/decisions/fix proof. |
| `review_checkpoint_publish` | Required idempotency_key/evidence_id/expected_revision; optional wait_seconds (default 2, range 0–60). Explicitly publishes finalized historical source counts, returning terminal facts or a pending receipt. |
| `review_checkpoint_read` | Required publication_id; compact stored publication state, without provider work. |
| `review_checkpoint_recover` | Required idempotency_key/publication_id/expected_revision; optional retry_unposted (default false) and wait_seconds. Observation-only recovery by default; uncertain posts are never blindly repeated. |
| `review_source_readiness` | Required pull_number; compact retained observations evaluated with current local policy, without provider work or merge authorization. |
| `jobs_create` | Required idempotency_key/title; optional brief/worker_id/status; compact job receipt. |
| `job_update` | Required job_id/expected_revision/idempotency_key and an editable field (including progress or what_changed). Progress may include summary, next, blocker and evidence. An explicit what_changed contains both title (up to 240 bytes) and body (up to 2000 bytes), and an optional independent summary expected_revision (read via summary API/CLI) to prevent replacing a newer summary; omission retains legacy last-write-wins summary replacement under the required job revision. Both empty withdraws the notes. It is authored separately from private progress and does not publish a project card. One guarded atomic update and compact receipt. |
| `project_search` | Project read access; required query, optional kind (job, note, finding), limit and cursor with the same query and kind. Read matching retained jobs, progress, notes and findings, without provider work or mutations. |
| `job_changes_list` | Project read access; optional days (1–30, default 14). Read explicitly authored What changed entries by descending retained date, with corrections and withdrawals reflected; at most 300 items. An uncertain date is a latest-possible start, not necessarily the true creation date. See [What changed](job-summaries.md#what-changed). |
| `worker_pause_replace` | Required idempotency_key/expected_revision/paused/reason; optional worker_id selects the target, with empty reason required for resume. |
| `worker_wake_location_claim` | Required idempotency_key/kind/host/target; enroll the bound worker’s existing Codex chat using its own host and thread. An identical claim does not replay history. See [wake delivery](worker-wake.md). |
| `worker_wake_location_clear` | Required idempotency_key; clear the bound worker’s own enrollment, invalidating later checks for its former generation. Does not recall a wake already handed off. |
| `job_summary_set` | Supply job_id, expected_job_revision, expected_revision, title, body and idempotency_key. Saves the summary without publishing it. |
| `job_primary_replace` | Required idempotency_key/expected_revision/job_id; optional worker_id selects the target, empty job ID clears. |
| `job_checklist_item_update` | Supply job_id, item_id, expected_revision, done and idempotency_key. Only the checklist revision guards this edit. |
| `job_checklist_replace` | Required idempotency_key/job_id/expected_job_revision/expected_revision/items; guarded ordered replacement and compact changed/unchanged receipt. |
| `note_create` | Required idempotency_key/body; optional worker_id/job_id/phase/kind; compact creation receipt. |
| `note_update` | Required idempotency_key/note_id/expected_revision plus selected scope/kind/body/status/status_reason fields; compact changed/unchanged receipt. |
| `inbox_send` | Required idempotency_key/recipient_worker_id/body; optional reply_to_message_id retains the parent and conversation. A fresh role/job address resolves the current holder at commit, including on replies. Use the exact, unambiguous retained worker ID for the same counterpart. Indirect receipts name the resolved worker; exact-key replay preserves the original delivery. |
| `inbox_seen` | Required idempotency_key/message_id; explicit recipient seen transition. |
| `inbox_ack` | Required idempotency_key/message_id; optional worker_id selects a recipient. Acknowledgment also establishes seen; another recipient requires project management. |

Review queue/run/attempt lists default to five entries. `map_editorial_read` defaults to five and accepts explicit limits from 1 to 10; other page limits use the API default when omitted and accept explicit values from 1 to 100. Reads never advance seen/ack state, change a job or write a checkpoint. Assigned jobs do not claim to contain primary-job or full resume context. Snapshot and event cursors have different scopes. Event reads retain no cursor and never automatically poll or resubscribe; an explicitly requested bounded wait can return an empty `timed_out` page. The finite snapshot/event operations are separate from the explicit quiet wait; none establishes idle-agent wakeup. Invalid, unknown, duplicate, exactly mis-cased, null or oversized tool fields fail before service work. Profile selectors cannot be supplied as tool arguments.

[Job progress](job-progress.md) owns update/checklist content limits, independent revisions, explicit archives and integration proof. Checklist replacement can remove or replace effective items and is annotated destructive; its immutable history remains available. Job updates and checklist operations perform no provider work.

Mutations require the caller to retain an explicit key and request; the adapter never generates a replacement key or automatically retries. Job edits require the current expected revision; empty brief or worker clears that field. A dispatched write with a lost, canceled or invalid response returns `outcome_unknown` when a tool result can be delivered. Host cancellation may suppress that result, so absence of a reply is never proof of rollback. For mutations with retained replay receipts, recover using the original request, key and binding. The exception is [`health_test_push`](instance-health.md#api-and-clients): check the notification topic before retrying; even the same key can send another notification. The in-process cooldown does not survive a restart. The [MCP annotations](https://modelcontextprotocol.io/specification/2025-11-25/schema#toolannotations) distinguish reads from writes. Repeating identical arguments for a replayable request retains the same explicit key and has no additional effect; job edits and review decision/fix corrections can replace effective fields while retained history remains; creation/checkpoint/send/receipt transitions add records or handling state. Job, message and evidence controls operate within the configured service. `review_start`, `review_request`, `review_source_refresh`, `review_checkpoint_publish` and `review_checkpoint_recover` are annotated open-world because they authorize external provider work; a queued receipt does not establish started or completed execution. The [CLI recovery rules](development.md#explicit-agent-mutations) also apply.

Message waits accept 1–60 seconds and source-refresh/checkpoint waits accept 0–60 seconds, preserving their typed-client and service limits. Review operation, selection and CI waits accept 0–900 seconds; the MCP adapter applies at most 90 seconds and includes `wait_capped` on a successful response to a longer explicit request. Its `applied_seconds` is the policy ceiling (90), not the forwarded wait duration: the remaining caller deadline can shorten the actual wait further. The CLI retains its 900-second wait limit for those operations. CI defaults to 90 seconds over MCP. Ordinary management waits retain their existing 50-second limit. Identity setup and response allowance remain bounded, and any earlier host deadline or cancellation takes precedence. The adapter fits review waits inside the remaining caller budget; it never retries a mutation or changes its request and key. See [CI waits](ci-wait.md) for reconnect and pinned-comparison behavior.

Results contain structured data with a compatibility text representation. Tool failures use `isError` and safe code/message/action plus bounded request ID/details where available. Standard output contains only MCP protocol frames; startup/connection diagnostics use standard error. When a caller supplies a progress token, a pending call may send a content-free MCP progress notification every 30 seconds; notifications stop before the final result. Stdio progress is best-effort: it uses deadline-capable output, a matching inherited pipe reopened on Linux, or a single nonblocking send on a connected Linux Unix stream socket. The original descriptor flags remain unchanged; unsupported outputs skip optional progress. Encoded stdio progress frames over 4 KiB are dropped before writing. If an optional send writes only a prefix, it retains at most the bounded remaining suffix and skips subsequent optional notifications until the next required write completes that exact suffix first. A failed suffix write still makes the stream unavailable rather than corrupting a later response. The adapter emits no provider scans or heartbeat content into tool results. Every service response and tool result is limited to 4 MiB; routine lists stay compact.

## Proof and limitations

SDK transport tests cover four legacy initialize versions (2024-11-05, 2025-03-26, 2025-06-18 and 2025-11-25) and the 2026-07-28 discovery/metadata path. An actual Linux stdio subprocess passed 11 packaged check groups, including all nine original non-event read tools under 2025-11-25, strict arguments, cancellation, the then-current total five-second deadline and reconnect after service restart. The official SDK command transport verified newest-protocol discovery, list and local context; the newest version does not use the legacy initialize sequence. Tests against actual public service handlers cover scoped reads, strict arguments, complete pages, privacy errors, cancellation and the then-current total five-second deadline, with unchanged domain/events/receipts and provider counts. Linux build, race tests, vet and Windows amd64/macOS arm64 cross-builds passed for the adapter slice.

Six additional packaged mutation groups passed through actual Linux stdio binaries, covering all five write tools, sixteen invalid-input cases with zero HTTP, scope/revision/replay/recipient transitions and revocation. An owned proxy committed writes before dropping, holding or canceling the response; each original attempt dispatched once, and explicit same-key recovery retained one effect. The deadline case completed in 5.003 seconds under the then-current total five-second call deadline; that historical check does not establish the current bootstrap-plus-operation budget. Mutation protocol proof uses 2025-11-25.

Seven packaged message-event groups passed with all sixteen tools discovered. Twenty-eight invalid argument cases made zero HTTP requests, including missing-credential precedence. Actual two-project read-grant snapshot/replay, repeated delivery, filtered pages and sent/seen/ack metadata preserved scope without changing recipient state. An actual four-second wait completed in 4.004 seconds; concurrent local context and scoped worker reads finished in 0.007 seconds on the same stdio session. Explicit JSON-RPC cancellation closed the forwarded HTTP wait in 0.003 seconds, and the then-current total five-second call deadline returned in 5.005 seconds without retry. That historical deadline check does not establish the current bootstrap-plus-operation budget. These are single-run observations, not throughput or host scheduling guarantees.

The 62-file Go/module manifest was unchanged before/after that run: SHA-256 `442352ccfee0a73fca72fd4677bb90205519f3e817b3532b6d58e29335d45fbf`. Actual `fcd` and `fcmcp` binaries and their private copies also remained unchanged. The run used local stdio protocol 2025-11-25; setup used read-only public GitHub repository verification and all disposable state/processes were removed.

These checks establish the SDK/protocol and service boundary, not compatibility with every installed agent host. Whether a pending tool permits other model work, delivers completion across turns, or wakes an idle chat remains separate host proof. Native Windows initialization/list/local-context and safe missing-credential behavior passed. Native Windows service-backed MCP read and job-create/replay checks also passed against actual `fcd`; all five mutation tools have Linux packaged proof. The [packaged smoke guide](../tools/packagedsmoke/README.md#native-platform-gate) records newer native Windows/macOS SDK execution, quiet-wait cancellation, concurrent reads and session reuse. Installed-agent-host delivery across turns remains unproven.

## Native review evidence

The [native evidence controls](review-controls.md#bound-cli-and-mcp) add explicit retained capture/adjudication reads and keyed finding decision, fix-reference and source-finalization tools. These local operations do not dispatch a review or contact providers. The [readiness tool](review-readiness.md#service-and-bound-tools) combines retained observations and current local policy without provider work; `include_readiness` on explicit source refresh requests its collection. The five [finding-route tools](review-routes.md#bound-controls) add explicit creation, incoming lists, full route reads, receiving decisions and guarded fix references. They are local, profile-bound operations with independent source and receiving revisions.

The three [public review checkpoint tools](review-publication.md#bound-controls) distinguish explicit GitHub publication from local source finalization. Their bounded wait returns useful terminal facts when available and a compact pending receipt otherwise. A lost response preserves the same source, request and key; observation-only recovery does not authorize a repost.

The [worker primary-job contract](worker-focus.md) owns focus semantics and proof. Current primary reads are compact selectors; they do not imply that the job brief, checkpoint or messages have been loaded. Zero revision is valid for an initial focus, checklist or worker-pause conflict and remains visible in safe error details.

## Discovery page boundary

The bounded current catalog fits on the first `tools/list` page (configured page size 160), including messaging, worker listing and pause tools. Cursor-aware clients still follow `nextCursor` for a larger catalog. Default discovery checks compare the complete expected tool set; a synthetic 161-tool server exercises actual 160-plus-one SDK pagination without changing production tools.

Clean source `e65315f3141fcba180499110cb0a5ad6f4948d6c` passed the actual packaged daemon/CLI/MCP stdio workload on its first run in 0.208 seconds, including first-page critical-tool assertions. All 567 tracked source/asset hashes and three clean CGO-free executable hashes stayed unchanged. The tested `fcmcp` SHA-256 was `36f9954648d3c12cbc45fd26212d22bf3cb8a234a90e603f258971c73ad2cf75`. Focused discovery/map and documentation-inventory checks, race and vet passed separately. This establishes the supplied server and official SDK behavior; it makes no claim about a particular installed agent host's pagination.

## Retained operation reads

For invalid arguments in review controls, queue changes, scheduling, notes and message waits, the adapter can name a declared field in `details.field`, including a nested path such as `rounds.cli.maximum`. The original parser decides validity. The adapter uses the schema only to explain a rejection. Unknown field names and submitted values stay out of the hint. A generic refusal can remain when the schema cannot express the constraint.

`review_operations_list` discovers one bounded page; `review_operation_read` returns compact status and original Hosted observer freshness by default, with `diagnostics: true` for full retained detail. See [retained review operations](review-operations.md) for the provider-free contract and proof boundaries.

## Explicit review selection tools

`review_start` accepts one durable channel selection with the caller's key and optional target/configuration assertions. `review_selection_read` observes a retained selection ID and its original native child, with optional bounded waiting. A `review_busy` response identifies another pending selection but creates no receipt and does not satisfy the refused caller's target assertion. Reads and canceled waits never authorize replacement work. See the [selection contract](review-round-controls.md#one-explicit-channel-front-run) for exact lifetime, authority and recovery semantics.

## Native project administration

The archive, restore, credential list, add and label tools accept an optional `target_project`. Selecting it uses the same credential without an acting worker. The server checks access to the selected project.

The bound service exposes `review_policy_read`, `review_policy_configure`, `review_execution_configure`, `worker_create`, `project_credential_grant`, `project_credential_update`, `project_credential_revoke` and `project_repository_set`. Mutation schemas require explicit keys and complete CAS inputs. Policy replacement includes `paused_channels`; execution configuration keeps an existing operator-bound capability and a nonempty queue. Grant takes a digest, never a raw secret. Management permissions and receipt replay follow the [local API](local-api.md#project-management-and-guarded-retirement).

`worker_retirement_read` reports bounded blockers; `worker_retire` rechecks them atomically with ordinary write permission. `workers_list` defaults to active identities and accepts explicit `include_retired`. `inbox_list` and `inbox_ack` accept a selected `worker_id`; only acknowledgement for another recipient requires management. The authenticated acting worker remains unchanged. The existing inbox snapshot and seen operations do not accept another worker selector.

Native presentation replacement/history/revision, public publication configuration/preview/apply/unpublish, and review import/transfer preview/apply tools delegate strict native documents to the existing validators. Public publication configuration, preview, apply, and unpublish require project management or instance administration. See the [publication authority contract](public-site.md#publication-api-and-administration) for the required authority. Publication apply retains the explicit preview hash and revision. Existing round-adoption and adoption-obligation tools remain registered once. Read and preview tools perform no provider action; write/destructive annotations distinguish guarded mutations. New operation-control, settlement, history-collection and publication-prepare adapters are not part of this prerequisite.
