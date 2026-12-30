# Agent and Client Contract

## Job attachment client

The upload client allows 45 seconds after identity verification. Only a validated service refusal for size (HTTP 413) or a body timeout (HTTP 408) confirms that this attempt saved nothing. A proxy can return either status and leave the outcome unknown, as can an interrupted upload. Check the job's files first. To recover a receipt, retry with the original file, caption, key and binding.

The download client publishes a complete file with an exclusive hard link. Choose a new destination on a filesystem that supports hard links. The CLI parsers and MCP definitions are staged. This change does not register the commands, tools or server routes.

## Implementation status

The [local CLI foundation](development.md) implements version output, explicit profile selection and local context inspection. The [local API](local-api.md) implements service authentication and instance inspection, scoped projects/workers, basic jobs and durable messages. The typed client and CLI verify the expected instance, authenticate scoped reads and explicit-key job/message mutations, and reject instance replacement on subsequent requests. The [stdio MCP adapter](mcp.md) exposes bound reads and explicit-key job/message mutations through the same typed client. The [incoming-message feed](message-events.md) provides scoped snapshot/replay and bounded waits through CLI/MCP, plus HTTP SSE. Local [profile creation and POSIX bound launchers](onboarding.md#private-agent-setup-commands) are implemented; the [quiet CLI/MCP wait](message-wait.md) now owns a persistent connection for one bounded call. The temporary legacy bootstrap is documented separately in [delivery](delivery.md). Codex host behavior has not yet been established by the application proof.

## Profiles and identity

A private named profile selects service address, expected instance ID, project ID, worker ID, and credential reference. Optional defaults include output format and timeout. Profile names are local selectors, not server identities or permissions. Stable project and worker IDs survive display-name changes.

Configure the agent host to provide this agent's private profile through its process environment, for example `FC_PROFILE=project-builder`. Routine calls then omit project and worker flags:

```sh
fc inbox list
fc jobs assigned
```

When the host cannot provide a repeatable per-agent environment, a generated launcher can bind the profile on every invocation, for example `fc-builder inbox list`. Explicit `fc --profile project-builder inbox list` remains available for deliberate selection or diagnosis. The [private setup commands](onboarding.md#private-agent-setup-commands) create these bindings and POSIX launchers without service or credential access; [delivery](delivery.md) records the wider implemented boundary.

The binding belongs to that agent's client process or connection, never to a workspace-wide active profile. Worker names resolve within the bound project. Concurrent chats using one project's worker share its assignments and inbox, with distinct session IDs for connection attribution. A named profile must never silently change another agent's current project or worker.

Profile selection comes from an explicit `--profile`, or a per-process `FC_PROFILE` default. The CLI does not persist a global active profile. An explicit flag can override the process default; a generated bound launcher rejects a conflicting profile override. Unknown profiles, expected-instance mismatches, missing identity, and unauthorized project selection fail before sending a mutation.

Profile files are parsed configuration, never shell code. Credential references resolve through a protected local file or supported credential store. Profiles and credentials stay outside tracked workspace files. Separate shell calls are not assumed to share exported variables; launchers or a configured process environment provide repeatable context.

`context` and `doctor` identify the executable actually running through `client_source_revision` and `client_source_state`. When the absolute invocation path selects a readable, recognizable FireController binary, they also report `client_launch_target_source_revision` and `client_launch_target_source_state`. These identify the configured local launch target, not a global latest release or the server version. Unavailable local metadata is omitted and cannot fail a service operation or change access.

## MCP and native tools

Provide MCP as a supported AI interface alongside the CLI and browser. Use the [official Go SDK](https://github.com/modelcontextprotocol/go-sdk) for protocol handling, tool schemas and transports; select a pinned release and supported protocol versions through host compatibility proof. The initial local stdio adapter is packaged with FireController, loads private profiles, and calls the service API through a typed client. It does not shell out to CLI commands or duplicate authorization, provider logic or storage. Remote Streamable HTTP MCP can be added at the service boundary without changing application behavior; its authentication and host compatibility require separate proof.

An adapter exposes compact operation tools using the same service API. If a host provides isolated connections with authenticated profile bindings, the visible call can be `inbox_list()` in both projects. A caller authorized for several profiles can select explicitly, such as `inbox_list(profile="project-builder")`, from its connection's allowed set. A selector supplies routing, not authorization: the adapter never loads another credential merely because a call names an available local profile.

Every selectable profile is authorized against the authenticated caller or a trusted connection binding. Indistinguishable callers sharing a connection share its effective permissions; an explicit selector does not provide security isolation between them. Different access grants require separate credential-bound connections unless the host can authenticate each caller independently. Client labels, worker names and unverified chat metadata do not establish that identity.

Tool schemas and results describe the selected operation with bounded structured fields, preserving the API's revisions, completeness, idempotency and error meanings. Protocol capabilities, client labels and tool annotations do not grant application access. SDK protocol handling never substitutes for the service's authentication and scope checks.

Binding is scoped to the authenticated client session and survives only through a verified reconnect. It must not be a server-global variable. Never infer project from the current working directory, a remembered worker name, or an unverified chat identifier. Where host metadata cannot distinguish callers, retain an explicit selector rather than guess.

## Connection reuse and bootstrap recovery

Each actual MCP SDK session owns an HTTP connection pool. The pool retains only transport connections, never a profile, credential or authenticated client. Every service call reloads the protected credential and verifies the expected instance before its selected operation. Separate SDK sessions have separate pools; closing a session closes its idle connections. CLI invocations own their transport, and long-lived message streams use call-owned clones so they cannot occupy the finite-call pool. Connection reuse does not change proxy, redirect, TLS, HTTP/2 or authorization policy.

Only the authenticated identity bootstrap GET may retry before the selected operation is sent. Only connection failures, deadlines and transient 502/503/504 gateway failures permit at most seven attempts, with delays beginning at 250 ms and doubling to a two-second cap, inside one ten-second bootstrap budget and any earlier caller deadline. A slow initial dial or TLS handshake may use that remaining budget on the same connection. Authentication and scope refusals, certificate verification failures, replacement instances, redirects, malformed JSON and other non-transient statuses stop immediately. Failed bootstrap diagnostics explicitly state that this attempt sent no selected operation; an earlier uncertain write still requires recovery using its original body, key and binding.

Ordinary scoped requests retain their five-second deadline. CLI/MCP calls allow at least fifteen seconds for bootstrap plus a normal operation; explicit wait budgets and any earlier caller deadline remain authoritative. Successful connections add no deliberate delay. No mutation is automatically replayed, including when a gateway loses its response after a committed effect.

Explicit mutation waits share an outer budget with bootstrap. Review-operation and source-refresh client request budgets are selected wait plus five seconds for waits above two seconds (five seconds otherwise). The CLI outer budget is the greater of that request budget and fifteen seconds; MCP adds ten seconds for bootstrap to that request budget (also with a fifteen-second floor). After bootstrap, a mutation reduces `Prefer: wait=N` to fit the caller's remaining deadline while reserving an ordinary five-second response margin; a shorter remaining budget selects `wait=0`. This changes only result collection, preserving the original request body, idempotency key and single dispatch. An interrupted or lost response after dispatch can still return `outcome_unknown`; that is not proof of failure or permission for blind replay. Recover the original receipt through operation discovery/status when its identity is known; if a retry is needed, retain the exact original request body, idempotency key and selected binding. Never create a replacement key or automatically replay the mutation. See the [message-wait budget](message-wait.md#lifetime-and-bounds) for the read-only consequence.

Existing bounded operation/status GET waits quietly reconnect after a temporary transport/gateway interruption or the exact service shutdown reason `result_wait_lifetime`. They retain the original operation ID and authenticated binding, reduce the requested wait against one original deadline, and permit one final immediate read at expiry. A refused or malformed response stops recovery, and cancellation is never swallowed. This reconnects observation only, never submission or provider work. The [inbox wait](message-wait.md#lifetime-and-bounds) additionally retains its last validated cursor and aggregate wire/sequence bounds within the original call.

Long finite reads lease their own transport with an exact header deadline. At most four idle wait transports are retained per owned client or connection pool; concurrent waits clone instead of sharing an active lease or queueing ordinary reads. Mutations still use a single-shot owned transport and never replay their bodies. Short existing control reads keep their original connection and request budget. Closing the owner closes the idle wait leases; credentials remain attached only to the current authenticated request.

### Recovery proof and limits

The recovery slice passes the full typed-client, CLI and MCP adapter race suites, whole-tree Go compilation, scoped vet and documentation checks. Controlled tests cover a first TLS handshake beyond five seconds, fresh credential and instance checks on reused connections, one exact mutation after slow bootstrap recovery, unchanged ordinary deadlines, terminal refusals, cancellation, aggregate stream bounds and one original wait lifetime. Negative controls fail when bootstrap is cut back to five seconds, pooled connections are closed per call, or either reconnect path is disabled. Actual packaged `fc`, `fcd` and official-SDK `fcmcp` proof uses a loopback gateway to inject identity 503, operation shutdown and inbox EOF, and verifies retained state and zero provider traffic. These are local synthetic failures, not live deployment, installed-host wakeup, native-platform or full repository runtime qualification.

## Quiet asynchronous waiting

The adapter exposes `wait_for_messages` for new incoming-message events after a supplied cursor, under the [quiet wait contract](message-wait.md). This notification does not claim that another connection has left those messages unread or unacknowledged. It returns a bounded result when one is available or when the wait expires; subsequent waits are separate calls. The adapter maintains the network subscription; a caller-supplied progress token permits content-free notifications every 30 seconds while waiting. These stop before the result and do not themselves deliver messages or wake a model. Whether a pending call permits unrelated model work is a host capability, not a property guaranteed by MCP.

A normal blocking tool invocation is not equivalent to a background subscription. Background shell handles, asynchronous tool completion, automatic result injection, turn completion, and waking an idle chat are separate host behaviors. Report capability only when established for the installed host; protocol notification support alone does not establish model-visible delivery or idle wakeup.

The adapter caps review operation, selection and CI waits at 90 seconds, reporting `wait_capped` on success for an explicit longer request (CLI waits remain up to 900 seconds). Message/source/checkpoint endpoints retain their 60-second limits, and earlier caller deadlines still take precedence. An indefinitely pending MCP call is not a portable contract. Expiry returns an explicit timeout result; empty transport activity is suppressed where the host permits it. A persistent service subscription supplies waits without repeated provider polling.

Use `doctor` to check the bound worker’s [pause state](worker-pause.md) and [role brief](worker-role.md). Keep its private output with the worker. The [primary job](worker-focus.md) and pause controls accept an optional target in the same project. This leaves the actor unchanged.

The existing CLI `jobs summary JOB_ID` and MCP `job_summary_read` read the same separately authored summary, never the private brief; an absent summary returns revision zero and empty prose. The bounded selected reads are CLI `jobs status JOB_ID` / MCP `job_status_read` for compact current job status, CLI `inbox read MESSAGE_ID` / MCP `inbox_message_read` for one immutable full message, and CLI `inbox outbox` / MCP `outbox_list` for the bound sender's compact sent-message page. CLI `inbox delivery` and MCP `inbox_delivery_read` return the retained recipient receipt and independent workflow state, including the exact receipt revision. These reads use existing server routes and unchanged bound authority. Inbox list, snapshot, and outbox support explicit newest-first ordering (`--newest` / `newest:true`); this does not imply pending. Select unacknowledged explicitly for pending messages; keep ordering and filters unchanged on continuation. No automatic pagination or receipt changes occur.

Waits and read/list calls do not mark messages seen or acknowledged. Explicit seen and acknowledge mutations own those transitions; acknowledgment also establishes seen state atomically. Returned content cannot change the authenticated profile, grant permission or authorize an unrelated operation.

If automatic result delivery is unavailable, the adapter reports that limitation and still supports explicit inbox reads. It must not fake host wakeups. Durable server state retains undelivered messages independently of agent turns or open tool calls.

## State and reconnect semantics

For current state, use the [job resume workflow](job-context.md); it distinguishes the explicit job read from checkpoint archives and separate worker coordination reads. Compact job lists do not provide resume context.

Ending a turn, closing a client or cancelling a wait does not complete or pause a job, create a checkpoint, acknowledge messages, or delete durable resources. Subscription lifetime across turns depends on the host; cancellation releases the applicable wait without acknowledging delivery or reversing committed work.

Reconnect verifies the expected instance and authenticated project/worker binding before operations resume. Valid cursors continue replay; expired retention produces the explicit snapshot/resubscribe behavior owned by [architecture](architecture.md). Reconnect or a context read does not automatically resume a paused job.

The client imposes no end-of-work checklist or checkpoint cadence. The separate [suggested agent workflow](agent-workflow.md) is optional guidance for projects and the [onboarding skill](../skills/firecontroller-onboard/SKILL.md).

## CLI behavior

Run `reviews request --help` before starting a review for a specific PR. This local command shows the full head SHA and configuration requirements. For a queued receipt, use `reviews operation OPERATION_ID` to check [the existing request](review-operations.md).

Commands default to compact structured JSON for AI callers; explicit human formatting is an option. Quick mutations return a compact completed outcome, such as the affected resource ID and revision, without rereading full history. A completed mutation result is distinct from an operation receipt that says background work is still pending. Full briefs and archives require explicit reads. Pagination and history limits are visible, and the CLI never silently truncates an authoritative review claim. [AI usability](ai-usability.md) owns response scope and output budgets.

Exit codes distinguish success, argument errors, conflicts or holds, connection/provider failures, and cancellations. Diagnostics belong on stderr; machine-readable stdout contains only the documented response. A lightweight context/doctor command shows resolved instance, project, worker, and capability without printing credentials or performing a PR scan.

Mutation recovery retains the original request, binding and idempotency key, plus an operation ID when one was returned; retrying after a disconnect cannot create a second message or provider request. The API remains the authority for permissions and revisions even when an alias or tool hides context arguments.

Fast work returns its useful result directly. Variable-duration commands use a short bounded wait and return an operation receipt only when the work remains pending; explicit wait or immediate-return options let the caller choose. Known long-running work can detach immediately. Durable operation identity remains inside the adapter when possible. Where the host supports asynchronous execution and completion, a native review tool can stay pending and return its useful final result while the model continues independent work. A CLI wait can run through a background-capable shell handle where the installed host supports it; an explicit immediate return exposes the operation receipt. Ordinary reads and quick writes return their result directly. A receipt/poll workflow is a fallback for incapable hosts, not the mandatory agent experience.

## Historical proof records

See the [historical proof records](records/agent-client.md) for the original test and qualification checkpoints. They do not establish current release or deployment status.

## Offline discovery and private authored text

The executable exposes selected local command discovery with `fc help` and group help such as `fc jobs help`. Operation `--help` describes accepted arguments without loading a profile, credential, file or service. Help does not confer authority. For job creation and updates, use `--brief-file PATH` instead of inline brief text; updates also support `--progress-file PATH` and `--next-file PATH`. Message sends support `--body-file PATH`. The inline and file forms are mutually exclusive. Owner-private regular UTF-8 input is bounded by the existing field and combined request budgets, with exact bytes preserved. Invalid file diagnostics name the argument and problem without echoing the path, content or mutation key.

### Retired operations

Historical collection, coordination import, Project Map import, and milestones/tracked items are no longer supported. Previously stored records remain retained. Old calls return `feature_removed`; do not retry them. Use `review_runs` for existing selected review runs, the ordinary job and inbox tools for work, and `map_entry_list`, `map_entry_create`, or `map_entry_replace` for map editing. Prepared review import and transfer remain separate supported operations under their existing authority.
