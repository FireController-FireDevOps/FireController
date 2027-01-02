# Agent and Client Contract

**In short:** agents use FireController through the `fc` command-line tool, an MCP adapter or the HTTP API. Each agent has a private profile that fixes its project and worker identity, results are short by default, and changes use explicit keys so a retry never applies twice. The rest of this page is the detailed reference.

## Implementation status

The [local CLI](#local-operation-help) implements version output, explicit profile selection and local context inspection. The [local API](local-api.md) implements service authentication and instance inspection, scoped projects/workers, basic jobs and durable messages. The typed client and CLI verify the expected instance, authenticate scoped reads and explicit-key job/message mutations, and reject instance replacement on subsequent requests. The [stdio MCP adapter](mcp.md) exposes bound reads and explicit-key job/message mutations through the same typed client. The [incoming-message feed](message-events.md) provides scoped snapshot/replay and bounded waits through CLI/MCP, plus HTTP SSE. Local [profile creation and POSIX bound launchers](onboarding.md#private-agent-setup-commands) are implemented; the [quiet CLI/MCP wait](message-wait.md) now owns a persistent connection for one bounded call. The temporary legacy bootstrap is documented separately in [delivery](delivery.md). [Worker contact](worker-presence.md) adds automatic connection attribution without routine flags or model-facing heartbeat output. The actual CLI wait proof below bounds established host behavior; native MCP concurrency and idle wakeup in an installed host remain unproved.

## Profiles and identity

A private named profile selects service address, expected instance ID, project ID, worker ID, and credential reference. Optional defaults include output format and timeout. Profile names are local selectors, not server identities or permissions. Stable project and worker IDs survive display-name changes.

Configure the agent host to provide this agent's private profile through its process environment, for example `FC_PROFILE=project-builder`. Routine calls then omit project and worker flags:

```sh
fc inbox list
fc jobs assigned
```

When the host cannot provide a repeatable per-agent environment, a generated launcher can bind the profile on every invocation, for example `fc-builder inbox list`. Explicit `fc --profile project-builder inbox list` remains available for deliberate selection or diagnosis. The [private setup commands](onboarding.md#private-agent-setup-commands) create these bindings and POSIX launchers without service or credential access; [delivery](delivery.md) records the wider implemented boundary.

Agent assigned-job discovery defaults to open work; CLI `--all` or MCP `status:"all"` explicitly includes completed assignments. Management lists and raw HTTP/typed-client filters retain their existing explicit semantics.

Agent inbox list/snapshot calls default to pending messages, including open questions and unacknowledged Controller notices that have been seen. CLI `--all` and explicit MCP `unacknowledged:false` include handled history. Keep that selection on pagination. Raw HTTP and typed clients retain their explicit filter semantics. These previews leave receipt state unchanged. See the [message lifecycle](local-api.md#durable-messages) for full reads and handling.

The binding belongs to that agent's client process or connection, never to a workspace-wide active profile. Worker names resolve within the bound project. Concurrent chats using one project's worker share its assignments and inbox, with distinct client connection IDs for contact attribution. A fresh CLI client has a fresh connection ID; this does not establish a stable host chat identity. See [worker contact](worker-presence.md). A named profile must never silently change another agent's current project or worker.

`context` and `doctor` identify the executable actually running through `client_source_revision` and `client_source_state`. When the absolute invocation path selects a readable, recognizable FireController binary, they also report `client_launch_target_source_revision` and `client_launch_target_source_state`. These identify the configured local launch target, not a global latest release or the server version. Unavailable local metadata is omitted and cannot fail a service operation or change access.

Managed installations can invoke a stable path such as `~/.local/lib/firecontroller/current/bin/fcmcp`, and [client updates](client-updates.md) atomically select a verified release through `current`; existing bound-launcher setup accepts that path through `--executable`. An already running MCP process keeps its original executable and schemas. When its selected launch target changes, one ordinary tool result carries a `client_update` notice for that target revision, with `blocking:false` and the original result intact. This advisory does not change the tool result, its success/error flag, operation status or control action; `client_update.next_action:reconnect_mcp` describes loading the installed client, not an operation hold or prerequisite. Reconnect through the host at a convenient point, using the same private binding to load the selected build, while continuing to interpret the original result normally. Ordinary results use an asynchronously refreshed local metadata snapshot: a slow filesystem can delay this optional notice until a later call, but cannot hold up the original tool receipt. Each MCP process permits at most one metadata probe in flight, with no request to the service. Host tool filters still apply. No automatic restart, identity switch or additional help call is required.

Profile selection comes from an explicit `--profile`, or a per-process `FC_PROFILE` default. The CLI does not persist a global active profile. An explicit flag can override the process default; a generated bound launcher rejects a conflicting profile override. Unknown profiles, expected-instance mismatches, missing identity, and unauthorized project selection fail before sending a mutation.

Profile files are parsed configuration, never shell code. Credential references resolve through a protected local file or supported credential store. Profiles and credentials stay outside tracked workspace files. Separate shell calls are not assumed to share exported variables; launchers or a configured process environment provide repeatable context.

### Agent inbox summary

The acting worker’s `fc inbox list` and MCP `inbox_list` responses start with a JSON `summary` field. It uses the first line of the [wake digest](worker-wake.md#wake-rule) and covers the whole pending inbox. It gives the pending count, the open question count, how many messages are at least one hour old, and the oldest message’s age, sender and short quoted preview when one exists. Answer each open question or close it as obsolete with a reason. Page size, cursor and list filters apply to the items. An explicit list of another worker’s inbox omits the summary.

## MCP and native tools

Provide MCP as a supported AI interface alongside the CLI and browser. Use the [official Go SDK](https://github.com/modelcontextprotocol/go-sdk) for protocol handling, tool schemas and transports; select a pinned release and supported protocol versions through host compatibility proof. The initial local stdio adapter is packaged with FireController, loads private profiles, and calls the service API through a typed client. It does not shell out to CLI commands or duplicate authorization, provider logic or storage. The [remote MCP contract](remote-mcp.md) defines the implemented remote endpoint, its static-token and OAuth credentials, and host compatibility proof.

An adapter exposes compact operation tools using the same service API. If a host provides isolated connections with authenticated profile bindings, the visible call can be `inbox_list()` in both projects. A caller authorized for several profiles can select explicitly, such as `inbox_list(profile="project-builder")`, from its connection's allowed set. A selector supplies routing, not authorization: the adapter never loads another credential merely because a call names an available local profile.

Every selectable profile is authorized against the authenticated caller or a trusted connection binding. Indistinguishable callers sharing a connection share its effective permissions; an explicit selector does not provide security isolation between them. Different access grants require separate credential-bound connections unless the host can authenticate each caller independently. Client labels, worker names and unverified chat metadata do not establish that identity.

Tool schemas and results describe the selected operation with bounded structured fields, preserving the API's revisions, completeness, idempotency and error meanings. Protocol capabilities, client labels and tool annotations do not grant application access. SDK protocol handling never substitutes for the service's authentication and scope checks.

Binding is scoped to the authenticated client session and survives only through a verified reconnect. It must not be a server-global variable. Never infer project from the current working directory, a remembered worker name, or an unverified chat identifier. Where host metadata cannot distinguish callers, retain an explicit selector rather than guess.

## Client releases and additive reads

A running MCP connection keeps the executable and source revision with which it started. Replacing a bound launcher updates future client processes; it does not update another agent's running process. MCP `context` and bound CLI `context` expose `client_source_revision` without contacting the service. An incompatible older connection requires one host reconnect using its same private binding, not a review retry, evidence import or credential change. Invalid-response recovery reports this distinction directly; matching client failures still require investigation of the selected resource.

Match the bound CLI or MCP release to the daemon when a Jobs read returns `invalid_response` after an upgrade or rollback. A newer client can reject an older daemon’s response if it omits required preview or progress fields; absence is not an empty checklist, missing notes or an unblocked job. Verify the running client revision before interpreting that response or changing job state.

Optional operation-wait metadata uses its existing `X-FC-Operation-Wait` negotiation. Version `2` includes CLI quota baseline/deadline metadata as well as Hosted cooldowns. Version `1` retains its Hosted contract and projects CLI waits to the actual pause flag without the newer baseline/deadline pair; queued state, original identity and wait action remain unchanged. The bound CLI advertises version `6` to retain both CLI allowance estimates and source-retry evidence; the browser advertises version `5` for allowance estimates and accepted Hosted queue priority. See the [source-retry compatibility contract](source-preparation-retry-design.md#compatibility-and-backup-gates) for the exact version boundaries. Version `3` preserves version `2` scheduling metadata and adds no execution authority. This is response projection only, not a separate scheduling model or permission to retry a mutation.

CI assessment reads use `X-FC-CI-Watch: change-v2` for [exact stable test-merge mismatch facts](review-ci.md#authority-and-candidate). Current CI waits use `change-v3` to add quiet passed-result rearming while retaining those mismatch facts; `change-v1` and `change-v2` waits retain failure/attention-only rearming and their respective response shapes. The [CI-wait contract](ci-wait.md) owns baseline semantics, terminal-only observation limits and server-before-client adoption. Capability projection adds no provider recollection or CI applicability change.

Compact operation-status readers ignore additional metadata fields and emit only their known typed fields. Required fields, exact casing, duplicate keys, known value types, state/action combinations, identities and response budgets remain validated. An added field cannot replace those existing meanings. Unknown metadata does not acquire authority or enter an agent's result. Tool arguments and mutation responses retain their strict contracts.

Hosted evidence readers retain provenance kinds as bounded labels. Inline-comment identity remains distinct; an extensible non-inline label must retain the existing review-bound source key, real review identity, fingerprint and location shape. Reading a compatible label does not authorize a new provider ingestion format, grant review credit or change finalization. The service's evidence admission remains responsible for its supported source formats.

## Quiet asynchronous waiting

The adapter exposes `wait_for_messages` for new incoming-message events after a supplied cursor, under the [quiet wait contract](message-wait.md). This notification does not claim that another connection has left those messages unread or unacknowledged. It returns a bounded result when one is available or when the wait expires; subsequent waits are separate calls. The adapter maintains the network subscription; keeping a connection open does not itself produce periodic model output. Whether a pending call permits unrelated model work is a host capability, not a property guaranteed by MCP.

A normal blocking tool invocation is not equivalent to a background subscription. Background shell handles, asynchronous tool completion, automatic result injection, turn completion, and waking an idle chat are separate host behaviors. Report capability only when established for the installed host; protocol notification support alone does not establish model-visible delivery or idle wakeup.

When completion unblocks ongoing parent work, use a verified host completion callback or notification rather than relying on a yielded shell handle: that handle requires manual collection and is not an alert. If native background delivery is unavailable, a bounded read-only observer may forward the terminal result through the host's parent-message mechanism. Establish delivery while the parent continues unrelated work without collecting the handle; report idle-chat wakeup separately. Use this adaptation where completion must reach the parent, rather than requiring an extra observer for every tool or wait.

The [coordination guidance](../../../firecontroller-use/references/coordination.md) explains independent background calls and cursor continuation when a host buffers shared execution-cell state. This host behavior does not change the service's signed-cursor replay contract.

[Concurrent bounded review waits](https://github.com/FireController-FireDevOps/FireController/blob/75d4bede909f88a46a08b2075e93df5018e1c276/internal/mcpadapter/concurrent_review_wait_test.go) and [incoming-message SSE waits](https://github.com/FireController-FireDevOps/FireController/blob/75d4bede909f88a46a08b2075e93df5018e1c276/internal/mcpadapter/concurrent_message_wait_test.go) use their own HTTP transports; the adapter does not hold unrelated tool calls behind those waits. The same-session SSE fixture keeps an actual server subscription pending while unrelated native message and job mutations plus explicit same-key replays finish, then joins the cancelled subscription. Host scheduling and result delivery remain separate. A yielded or “still running” tool cell is not a service receipt or evidence that a mutation is blocked; a host may collect several calls together and defer a quick result behind another pending call. Collect the original result or handle rather than resending a mutation because its cell yielded. After a genuinely unknown write outcome, retain the exact request, key and binding under the recovery rules below.

Message and result waits accept up to 900 seconds. MCP caps the quiet interval at 90 seconds, or 70 for `actions_run_read`. A longer request carries `wait_capped` on success with the requested seconds and the tool's ceiling in `applied_seconds`. An earlier caller deadline can shorten the forwarded wait further. Repeat with the returned cursor or `observation_key`, or run a longer CLI wait in a background shell. On 26 December 2026 a quiet request through the Codex connector failed after 120 seconds with MCP error `-32603`. Remote calls share one [110-second deadline](remote-mcp.md#local-transport-limits). After connector setup the adapter shortens the quiet interval as needed to leave 5 seconds for a response. For an Actions run wait it reserves 20 seconds for service setup and 25 seconds for the final read and response. Adding `wait_capped` preserves numeric IDs exactly. A failed access check still returns an error. Configure the MCP host timeout to at least 120 seconds. The adapter also sends progress every 30 seconds when the call carries a progress token, which keeps direct Streamable HTTP and stdio connections open; a claude.ai connector does not pass that progress through. CLI inbox waits default to 300 seconds. Expiry returns the documented timeout or retained pending result, and the persistent service subscription produces no model-facing keepalive output. Host response delivery and idle-chat wakeup remain separate capabilities.

Within the service, positive result waits quietly retry a refused local database read admission while their original selected wait still has time remaining. Every attempt reauthorizes and reads current state; the deadline is never restarted and no provider request or mutation is retried. Immediate reads, waiter-capacity refusals, authorization failures, failed queries, cancellation and service shutdown retain their normal HTTP behavior. At expiry the final fresh read retains its ordinary bounded response margin; it cannot start another retry window. This service behavior applies to review operations and selections, source refresh, checkpoint publication and CI watches. Message streams retain their separate cursor/reconnect contract.

CLI/MCP positive waits for existing review operations, selection results, review activity and pinned CI watches reconnect quietly after a temporary connection failure, HTTP 502/503/504 gateway outage or explicitly identified service shutdown. They preserve the original deadline, resource identity, pins/cursors and credential binding, with bounded backoff; a failed first connection does not require a separate manual rearm. Each repeated read is reauthorized normally. Immediate reads, local cancellation/deadlines, authorization or instance mismatches, unknown failures and capacity refusals remain terminal. Review requests, selection starts and other mutations are never retried by this mechanism.

Read-only finite result waits keep their existing per-call context, HTTP client and response-header deadlines. A client owner retains at most four idle wait transports, separately from ordinary control and identity reads. Each request exclusively leases a transport with its exact timeout; a miss clones immediately instead of waiting for a lease or consuming the ordinary connection slots. Repeated matching waits can reuse a connection, while different budgets retain separate settings. Credentials and binding headers are supplied anew by each authenticated request, not stored by the cache. Borrowed clients share this idle cache until their transport owner closes; standalone clients own and close theirs. Eviction and owner shutdown close idle connections, including a leased transport released after shutdown, without cancelling active calls. Mutation result waits and message streams retain their existing independent transport lifetimes. This reduces repeated cold connection setup; first-use setup still spends the existing wait budget and it does not establish the cause or repair of any observed timeout.

Full and compact operation result reads expose the same optional sanitized `details.transport` as [CI watches](ci-wait.md): local transport phase, total elapsed milliseconds, requested and final-attempt wait seconds, and attempt count. `response_started` proves only that a response byte arrived, not a parsed HTTP status or valid result. The fields explain interrupted reads without changing stable errors, budgets, reconnection policy, or successful/server-refusal responses. They contain no addresses, headers, credentials or raw errors.

Waits and list previews leave receipts unchanged. Full [report reads](local-api.md#durable-messages) by a write-authorized recipient establish seen state. Returned content cannot change the authenticated profile, grant permission or authorize an unrelated operation.

If automatic result delivery is unavailable, the adapter reports that limitation and still supports explicit inbox reads. It must not fake host wakeups. Durable server state retains undelivered messages independently of agent turns or open tool calls.

## State and reconnect semantics

[Job state](job-state.md) has one current progress record alongside the stable task brief. One guarded update changes selected fields and progress; omitted fields remain unchanged and history is automatic. The ordinary job read returns the full current brief/progress, remaining checklist/counts and pending attached-note previews under the completeness rules in [AI usability](ai-usability.md). Lists remain compact; full note bodies, additional pages, worker coordination and archives require deliberate reads.

Ending a turn, closing a client or cancelling a wait does not complete or pause a job, update progress, acknowledge messages, or delete durable resources. Subscription lifetime across turns depends on the host; cancellation releases the applicable wait without acknowledging delivery or reversing committed work.

If a review-operation or CI wait cannot recover, CLI/MCP diagnostics retain the validated original operation ID or PR/head/base targets. Manual resumption uses those same identities; an interrupted wait does not authorize a new review, change its result or require reconstructing its target from surrounding chat.

Reconnect verifies the expected instance and authenticated project/worker binding before operations resume. Valid cursors continue replay; expired retention produces the explicit snapshot/resubscribe behavior owned by [architecture](architecture.md). Reconnect or a job read does not automatically resume a paused job.

The client imposes no end-of-work checklist or progress-update cadence. The [everyday skill](../../../firecontroller-use/SKILL.md) is optional guidance for projects and the [onboarding skill](https://github.com/FireController-FireDevOps/FireController/blob/75d4bede909f88a46a08b2075e93df5018e1c276/skills/firecontroller-onboard/SKILL.md).

## CLI behavior

Commands default to compact structured JSON for AI callers; explicit human formatting is an option. Quick mutations return a compact completed outcome, such as the affected resource ID and revision, without rereading full history. A completed mutation result is distinct from an operation receipt that says background work is still pending. Full briefs and archives require explicit reads. Pagination and history limits are visible, and the CLI never silently truncates an authoritative review claim. [AI usability](ai-usability.md) owns response scope and output budgets.

Exit codes distinguish success, argument errors, conflicts or holds, connection/provider failures, and cancellations. Diagnostics belong on stderr; machine-readable stdout contains only the documented response. A lightweight context/doctor command shows resolved instance, project, worker, and capability without printing credentials or performing a PR scan.

A guarded revision conflict reports a changed record and retains its safe current-revision detail. Recovery is to read the current record, preserve concurrent edits and reapply only the intended change with current guards and a new idempotency key. This is distinct from an authorization refusal or an uncertain mutation outcome. The client never retries a stale write or substitutes the latest guard automatically; uncertain outcomes retain the original request and key for recovery.

An `idempotency_conflict` means the key already belongs to a different request. Use a new key only for a new message or other new request.

Mutation recovery retains the original request, binding and idempotency key, plus an operation ID when one was returned; retrying after a disconnect cannot create a second message or provider request. The API remains the authority for permissions and revisions even when an alias or tool hides context arguments.

Service identity verification precedes the selected operation. Only transient connection/read timeouts or HTTP 502/503/504 can repeat that identity GET, with the same credential and expected instance, for at most seven attempts inside the existing ten-second bootstrap budget and the caller’s cancellation/deadline. Retry waits begin at 250 milliseconds, then 500 milliseconds and one second, and cap at two seconds. Successful reads add no retry delay. Authentication and scope refusals, certificate verification failures, redirects, malformed replies, instance mismatch and other non-transient statuses stop immediately. The selected operation is never dispatched during bootstrap or automatically repeated. CLI/MCP ordinary calls allow fifteen seconds overall for bootstrap plus their existing five-second operation limit; longer calls retain their existing total budgets and the MCP host ceiling. If transient bootstrap retries still fail, the client reports temporary service unavailability and that this attempt did not send the selected operation; a profile or credential change is not a prerequisite for recovery. A write retry retains its exact request, idempotency key and binding; a failed identity check does not establish the outcome of an earlier ambiguous write. Failures after write dispatch retain the existing unknown-outcome recovery contract.

The CLI and MCP allow 45 seconds for a [job file upload](job-files.md) after the ten-second identity allowance. A proxy timeout or size refusal without a valid service response keeps the unknown outcome and same-key recovery advice.

CLI review requests, source refreshes, checkpoint publication and publication recovery reserve ten seconds for identity bootstrap in addition to their existing selected operation wait budget. This matches MCP without adding a second MCP allowance or widening ordinary HTTP request deadlines. After identity verification, an earlier caller or host deadline can shorten the forwarded `Prefer: wait=N` to leave five seconds for the response. A deadline after mutation dispatch still reports `outcome_unknown`, even if durable work committed. Recover the original receipt using its operation identity when available; any retry must preserve the exact original request body, idempotency key and selected binding, never a replacement key or blind replay.

The identity GET can spend the remaining bootstrap budget establishing its first connection, including DNS, proxy negotiation and TLS, instead of abandoning that connection at the ordinary five-second operation limit. Dial and TLS timers are bounded at ten seconds, the identity request and all its retries share the same ten-second deadline, and waiting for response headers remains capped at five seconds. Ordinary reads and writes still have a five-second total request deadline, including connection establishment. Identity verification keeps the established connection available for the selected operation. A persistent MCP session also reuses it across later calls while reloading the credential and verifying identity each time; separate CLI processes start fresh connections. Reuse helps only after a connection succeeds and does not bypass an unavailable service or an authorization refusal.

MCP review result waits are upper bounds within the selected tool deadline, which includes ten seconds for identity verification in addition to the ordinary response budget. After identity verification, the adapter limits the forwarded HTTP wait using the remaining deadline and a five-second response margin; zero selects an immediate retained-status read. Connection recovery therefore cannot silently consume the response margin while still asking the service for the full original wait. A shorter collection can return the same pending operation or receipt; it supplies no completion claim, retry or additional action. Actual connection, response and cancellation failures retain their error behavior. The separate [message stream contract](message-wait.md) owns SSE readiness and quiet timeouts.

An authenticated HTTP 503 `overloaded` read response means the controller temporarily could not complete the read; it does not diagnose an identity or access problem. Clients retain its code, status and `request_id`, provide same-read recovery guidance and omit private server prose. These failures do not start automatic polling. Mutation failures retain their separate exact-request/key unknown-outcome recovery contract.

Fast work returns its useful result directly. Variable-duration commands use a short bounded wait and return an operation receipt only when the work remains pending; explicit wait or immediate-return options let the caller choose. Known long-running work can detach immediately. Durable operation identity remains inside the adapter when possible. Where the host supports asynchronous execution and completion, a native review tool can stay pending and return its useful final result while the model continues independent work. A CLI wait can run through a background-capable shell handle where the installed host supports it; an explicit immediate return exposes the operation receipt. Ordinary reads and quick writes return their result directly. A receipt/poll workflow is a fallback for incapable hosts, not the mandatory agent experience.

## Explicit Actions update-age diagnostic

Use `reviews actions-liveness --age-hours 24 --limit 10` or MCP `actions_liveness_read` only for an explicit bounded read of the bound project's configured repository. This is a provider read, not an ordinary stored view or a recurring watchdog. It uses existing source workers, refuses unavailable/busy admission and never automatically retries. The [provider observation contract](provider-observations.md#explicit-actions-diagnostic-read) defines byte/count limits, omitted rows and current authorization checks. `capacity: unknown` and non-atomic bucket completeness are deliberate: an aged run is not a dead run, and neither a result nor an empty scan permits cancellation, recovery or a passing CI claim.

For one selected run, use `reviews actions-run --run N --attempt N` or MCP `actions_run_read`; the current expected attempt is mandatory and cannot silently advance. To hear when it ends, add `--wait-seconds N` (MCP `wait_seconds`) instead of rereading. This shares the same one-shot admission, not an independent scan loop. The [selected-run contract](provider-observations.md#exact-selected-run-job-diagnostic) defines exact identities, bounded complete counts and omissions. Observed job state is not a heartbeat, capacity verdict or permission to recover the run.

## Local operation help

Use `fc help` for groups and `fc COMMAND OPERATION --help` for arguments. Help and version work without loading a profile. `fc context` reads the local binding. Use `fc doctor` to verify it with the server. A command appearing in help does not grant permission to run it.

The managed client refresh installs `fctl` on the user PATH so shells that provide an `fc` builtin can invoke the FireController executable directly. Use the same profile selection and arguments with either executable name. See [client updates](client-updates.md).

Text-file alternatives preserve exact UTF-8 content: `inbox send --body-file PATH`, `jobs create --brief-file PATH`, and `jobs update` with `--brief-file`, `--progress-file`, `--next-file` or `--blocker-file`. Each conflicts with its matching inline option. Inputs must be regular private files (no symlinks; owner-private permissions on POSIX), bounded by the matching field's byte limit: message 16 KiB, brief 32 KiB, progress/next 8 KiB, blocker 4 KiB. Progress also retains its combined limit. Empty files clear optional text where permitted; message bodies must remain nonblank. Exact bytes form the ordinary request: retain the file contents, binding and original key after an uncertain mutation. An edited file is a changed request, not a safe retry. An oversized regular file reports its flag, observed byte size and limit before profile or network access, without exposing its path or contents. Unsafe POSIX permissions produce an explicit flag-specific diagnostic with `0600` guidance before profile or network access. Correct permissions without changing the contents or original key; the CLI never changes file permissions itself.

## Recovering review operations

Use `fc reviews operations` to find pending local operations when their receipt IDs are unavailable. Optional `--pr`, `--channel`, `--limit` and `--cursor` select one explicit page; `--all` includes terminal history. This is a provider-free read, with no automatic continuation or review request. See [operation discovery](review-operations.md) for exact filters and cursor behavior. For a quiet inbox subscription, see [message waits](message-wait.md).

## Private profile file

Use the local [profile setup commands](onboarding.md#private-agent-setup-commands) to create a private configuration and optional POSIX bound launcher. Setup returns the configured identity with `verified: false`; `doctor` performs the separate authenticated check. Creation requires explicit profile selectors, preserves existing files, and never provisions or reads credentials.

The default file is `firecontroller/profiles.json` under the OS user configuration directory. Linux honors an absolute `XDG_CONFIG_HOME`, otherwise `$HOME/.config`. Windows uses `APPDATA`; macOS uses `$HOME/Library/Application Support`. An unavailable or relative default directory fails rather than selecting a file from the working directory. An explicit `--profiles-file PATH` overrides the file location. CLI and MCP use one shared resolver. Windows prefers the exact `APPDATA` spelling and selects a stable case variant only when it is absent; neither interface depends on map iteration order. The shared resolver table passed on Linux and in a native Windows Go test executable; this is focused path-selection proof, not a new claim about Windows filesystem isolation.

Store this file outside the tracked checkout with permissions suitable for private configuration:

```json
{
  "version": 1,
  "profiles": {
    "project-builder": {
      "server_url": "http://127.0.0.1:8080",
      "instance_id": "instance-local",
      "project_id": "project-example",
      "worker_id": "builder",
      "credential_file": "credentials/builder.token"
    }
  }
}
```

The configuration must be a regular file containing valid UTF-8 and strict JSON with known, exactly cased fields and unique keys, at most 1 MiB. The CLI checks file kind before opening and again before reading; FIFO, device, and directory inputs fail with `profiles_not_regular`. Malformed UTF-8 bytes and unpaired Unicode surrogate escapes fail with `profiles_invalid_encoding` before JSON decoding can repair identity text. Valid surrogate pairs, Unicode literals (including U+FFFD), and escaped-backslash literal text remain valid. All configured profiles currently require valid nonempty identity fields and a credential-file reference. Remote URLs require HTTPS; HTTP is restricted to literal loopback addresses or `localhost`. URLs cannot contain embedded credentials, queries, or fragments. The local `context` command validates the credential reference as required text and never resolves or opens it. Service commands resolve a relative reference against the profile file directory and load a bounded owner-private regular credential file; they never evaluate shell or environment expressions.

```sh
fc --profiles-file /private/profiles.json --profile project-builder context
```

An explicit profile overrides the per-process `FC_PROFILE` default. There is no persisted active profile. The response contains only `profile`, `server_url`, `instance_id`, `project_id`, and `worker_id`; these are local configuration, not verified server facts. Success uses compact JSON on stdout. Failures use a stable code, message, and next action as JSON on stderr with clean stdout. Exit codes are 0 for success, 2 for arguments or invalid operation options, 3 for local configuration/credential/output failures, 4 for instance mismatch or conflicts, 5 for connection/service failure or the service deadline, and 6 for explicit caller/signal cancellation. Mutation recovery uses the caller's explicit idempotency key.

## Read-only agent commands

Supply `FC_PROFILE` through the agent host's process environment or select `--profile` explicitly. Profiles remain private, per-process bindings; selecting one never changes another agent's identity. Relative credential paths resolve against the profile file, independent of the command working directory.

Read the complete job before resuming it. `jobs history` lists private revisions oldest first. Use `jobs revision` for an exact revision, `jobs log` for [events](job-history.md) newest first and `jobs progress-history` for progress alone. A job read includes pending notes attached to that job. Use `notes list` separately for worker reminders.

A review queue or pull read shows stored state. Read `reviews attempts` for the original producer, `reviews runs` for summaries and `reviews run` for the full findings and fixes. Keep the snapshot when paging. For [prepared imports](review-import.md#selected-sources-and-destination), preview the exact source first and retain its digest and apply key.

A list or status preview can omit instructions. Use [checklist revisions](job-progress.md) for checklist edits. A full inbox read can mark a report seen under the [report read rule](local-api.md#durable-messages). List and wait operations leave reports alone.

Project management also supports [prepared review import](review-import.md#selected-sources-and-destination) through `fc reviews import-preview --file ABSOLUTE_PATH` and `fc reviews import-apply --file ABSOLUTE_PATH --preview SHA256 --key KEY`. Preview is provider-free and read-only; apply uses the existing guarded observation receipt. Select a profile with the owning contract's project-management or instance-administration authority; ordinary project read/write permission is insufficient.

Review queue/run lists accept `--limit` and `--cursor`; omitted limits select five entries. Review selectors validate before credentials or HTTP, and reads perform no provider refresh or review execution. Source timestamps and completeness remain observations, not readiness.

List/history/thread reads accept `--limit` and `--cursor`; jobs accept `--status`, and `jobs list` also accepts `--worker`. The list-only `--status open` filter selects active, blocked and parked jobs in priority order across pages; see [job read filters](local-api.md#basic-jobs). MCP `jobs_list` and `jobs_assigned` support the same filter, while job mutations accept only stored statuses. Assigned jobs are a compact assignment list, without primary-job or full current-job context claims. A full inbox read can mark a report seen. Job status and configuration require explicit mutations. Unknown flags, repeated options and unsupported commands fail before credential loading or network work.

Service reads share one five-second command budget across the initial authenticated instance check and the requested read. Each scoped request carries the expected instance and bound worker; the server rejects a replacement instance before exposing data. The reusable typed client rejects redirects, invalid Unicode/duplicate or incomplete JSON, contradictory pagination and oversized responses. Explicit detail/history limits are larger than compact lists; errors have a separate small budget and preserve safe codes, current revision and request identity without dumping raw responses.

Profile/credential errors and local command results remain separate from service authentication errors. Linux ordinary private-file controls do not establish hostile same-user filesystem isolation. Native Windows CLI/profile and MCP stdio smoke passed. Fifteen additional native Windows service-backed groups passed for doctor, scoped job/message reads and mutations, original-key replay, recipient seen/ack, MCP reads and job-create/replay, and service restart retaining instance identity and receipts. Platform access-control strength and real host asynchronous delivery remain unproven; the packaged smoke guide records newer native macOS workload proof.

Native execution reads and explicit-key requests are described in [review execution](review-execution.md#bound-execution-tools). Native CLI/hosted evidence reads and guarded decision/fix/finalization commands are described in [review evidence controls](review-controls.md#bound-cli-and-mcp). They operate on native evidence IDs, independently of imported browser run IDs.

## Small editorial changes

Use `fc map update ENTRY_ID --expect-revision N --file /private/changes.json --key KEY` to submit only changed editable Project fields. Omitted fields remain unchanged; see [Project authoring](project-map.md#authoring-without-duplicate-progress).

Administrator `fc publication prepare --file /private/changes.json --output /private/prepared-publication.json` preserves existing approved content while selecting explicit linked revisions. It returns the prepared path and preview hash for the existing apply command, without publishing. See [compact publication preparation](public-site.md#compact-linked-publication-preparation). The file holds the exact full request so uncertain apply recovery never reconstructs it from changed state.

## Explicit agent mutations

Notes default to a reminder for the bound worker. Resolving a note requires only the changed fields. Pausing or resuming a worker uses the pause revision, independent of job revisions. Job summaries have [their own revision](job-summaries.md) and stay private until published. Checklist replacement needs both the job and checklist revisions.

[Primary-job replacement](worker-focus.md#agent-surfaces-and-proof) uses `jobs primary-set JOB_ID` or `jobs primary-clear`, with the independent focus `--expect-revision` and explicit `--key`. The target worker comes from the profile. It never changes job status or selects a primary automatically.

Quick local mutations use the same private profile and one five-second command budget. They send one request and return a compact completed resource/revision result; they do not reread full history. Such a result is not a pending-operation receipt. Variable-duration [review execution](review-execution.md#collecting-review-results), [source refresh](review-source.md) and explicit [public review checkpoints](review-publication.md) wait briefly for a useful result, with an operation receipt as fallback and an explicit wait override. Each invocation requires an explicit `--key` of at most 128 printable ASCII bytes without surrounding whitespace. Use a distinct key for each intended action and preserve it with the exact normalized request and binding for recovery. No command silently generates a replacement key or retries after a transport failure.

The parser rejects incomplete, repeated, oversized and malformed arguments before opening profiles or credentials or contacting the service. Brief and body text remain exact UTF-8; selected title/assignment normalization follows the API. Omitted edit fields stay unchanged. Guarded edits return the current revision on conflict. A retained key replays the original receipt after current authorization; it never overwrites a newer revision.

A disconnected, timed-out or canceled write can already have committed. Such diagnostics include `outcome_unknown: true` and instruct the caller to recover with the same key, request and instance/worker binding. Invalid receipts and failures writing a successful receipt to stdout also preserve that uncertainty. Pre-dispatch cancellation and validated request refusals do not claim an uncertain commit. Never turn an unknown outcome into a new action by creating another key. The server remains the authority for receipt replay and access.

The client does not keep a retry journal. Callers retain the key, request and originating binding; changing a profile or rebinding to a restored instance is not recovery of that pending action.

Project writers use `reviews queue-add`, `reviews queue-move`, `reviews queue-remove`, `reviews queue-restore`, and `reviews queue-reorder` for [routine queue changes](review-execution.md#routine-queue-changes). These commands require the configuration revision and an explicit key. The execution queue and Delivery update in one transaction without provider calls.

Ordinary explicit PR work follows [merged/closed inbox notices](review-notifications.md) for the acting worker automatically. Optional `reviews follow PR` and `reviews unfollow PR` take `--expect-revision N --key KEY` after reading `reviews following PR`; an explicit unfollow survives later work. These controls do not enroll or assign a PR or request provider work.

Project-writer [selected queue edits](review-workspace.md#selected-queue-edits) use `reviews queue-edit --file /private/queue-edit.json --key KEY`. They change only selected PR metadata and visibility, preserving omitted work and review history. They keep the same explicit-key recovery and ordinary command budget; they do not request reviews or provider refreshes.

The [project-map agent commands](project-map.md#agent-commands) add explicit compact map reads, full guarded editorial replacements and independent job/workstream references. Ordinary job/context reads do not expand map content.

## Incoming message replay

`fc inbox sent` rediscovers this bound sender’s outgoing handoffs and recipient handling state; its filters/order match inbox list and its cursors remain distinct. `fc inbox delivery MESSAGE_ID` reads only the selected current recipient receipt. MCP equivalents are `outbox_list` and `inbox_delivery_read`. Both are read-only and never change identity or acknowledge for the recipient.

`fc inbox snapshot` and `fc inbox events` expose the scoped [message-event API](message-events.md). Snapshot includes a compact inbox page and its same-transaction event cursor. Agent `inbox list` and `inbox snapshot` default to unacknowledged messages. `--unacknowledged` remains an explicit spelling of that default; `--all` includes handled history and conflicts with `--unread`/`--unacknowledged`. Preserve the same selection on continuation; history cursors cannot substitute for pending cursors. Raw HTTP and typed-client filter semantics remain explicit and unchanged. Events replays one page or waits up to four seconds for a relevant change, within the normal five-second command budget. See the [message lifecycle](local-api.md#durable-messages) for full reads, receipt transitions and bulk actions. The explicit [quiet wait](message-wait.md), `fc inbox wait --cursor CURSOR`, consumes the persistent stream and returns the first new incoming-message event page or a bounded timeout; its default wait is 25 seconds, with no intermediate heartbeat output.

## Public website administration

The profile-bound `fc publication read`, `preview`, `apply` and `unpublish` commands configure opt-in anonymous project content under a project-management or instance-administrator profile. The [public website contract](public-site.md#agent-setup-commands) owns the input format, preview hash, exact retry and private/public field boundary. Routine worker commands do not load publication manifests or expose private records to the public site.

## Per-PR review round controls

The [round-control guide](review-round-controls.md#bound-commands-and-api) owns administrator `fc reviews rounds read|grant|close|taper`, additional minimum/maximum/exact semantics, MCP arguments and exact-key recovery. Mutations use `--expect-revision` (`--expected-revision` remains a compatible alias; do not combine them) and an explicit original `--key`. These are compact local operations; granting, closing or changing taper does not itself start or cancel provider work.

## Start the next review

The bound command selects one channel’s earliest unfinished target through the service. An expected PR is optional and asserts the selection. Each call authorizes at most one review, using an explicit key; ordinary inspection reads stay provider-free. The [round-control contract](review-round-controls.md#one-explicit-next-review-run) owns selection, waiting, replay and recovery.

```sh
fc reviews start --channel cli --key next-cli-review
fc reviews start --channel hosted --expect-pr 42 --key hosted-42 --wait-seconds 900
fc reviews run-read --selection-id review_selection_0123456789abcdef0123456789abcdef
```

`start` defaults to a two-second wait, returning a useful terminal result when available or the original compact selection receipt when work remains pending. `run-read` defaults to no wait. Immediate return uses `--wait-seconds 0`. Preserve the original key and arguments after uncertain output; another key authorizes another selection. Historical `reviews run RUN_ID` remains a separate retained-history read.

## Compact review and job reads

`jobs status JOB_ID` returns current status/revision/assignment, bounded progress/next/blocker previews with truncation flags, and evidence count. Full job reads remain the resume contract. `reviews queue --active` selects only open PRs before paging, using a snapshot-bound compact scalar response; the default queue and history remain available. Agent `reviews runs PR` output preserves each run’s own dates and continuation without unrelated workspace-origin timestamps.

`reviews operation OPERATION_ID [--wait-seconds N]` returns compact retained stage, cause, next action and original evidence handle when available. Use `--diagnostics` for the complete original operation. The wait uses completion notifications and does not restart provider work. `reviews decide-batch EVIDENCE_ID --file PRIVATE --key KEY` and `reviews fix-batch EVIDENCE_ID --file PRIVATE --key KEY` apply explicit same-evidence items atomically; see [review controls](review-controls.md#atomic-selected-finding-batches). Matching local `--help` gives the request shape before loading credentials.

## Proof records

Executed proof, QA and validation records for this contract are in [records/agent-client.md](records/agent-client.md).
