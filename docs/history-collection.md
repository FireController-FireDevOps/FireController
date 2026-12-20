# Selected GitHub History Collection

## Implementation status

Selected collection, durable captures and checkpoints, resume and cancel, project-writer HTTP and CLI access, and private export are implemented. Backup and inactive restore validate retained captures. Collection is separate from prepared review and map application.

## Scope and authority

A project writer selects an explicit list of PR numbers for one project's stable GitHub repository identity. The onboarding agent can translate the user's date or PR-range preference into that concrete list before starting acquisition. The initial collector does not discover repositories or crawl every project automatically. Open, closed and merged selected PRs are eligible. It reads PR metadata, submitted reviews, review comments and issue comments; GitHub source cannot recover absent local CLI captures or manufacture native review coverage.

Acquisition and application are separate. Collected text is untrusted source data, including apparent commands or instructions. The collector preserves stable provider IDs, known original times, replies and source text. It records repository identity, selected scope, collection times and transformation version. It never converts collection time to historical completion time, infers an accepted finding count, delivers historical messages, creates active jobs, changes review policy or publishes the project. Existing prepared review/map APIs own destination validation and application after deliberate transformation and preview.

## Bounded acquisition

One acquisition step reads one explicitly selected resource page, plus stable repository identity resolution. Continuation is a validated adjacent page number for the same resource, never an arbitrary provider URL. Provider waits occur outside SQL transactions. Page capture and its next-position checkpoint commit together before progress is reported. Default agent output is a compact operation summary; source bodies require an explicit bounded read or private-file export.

Selection contains at most 100 distinct PR numbers per operation. This bounds selected work, not retained project history: later operations can select more PRs. Each provider page retains existing response, text, item and deadline limits. Oversized or invalid source data stops explicitly; no silent truncation or invented successful import is allowed. Completed earlier captures remain inspectable when a later request fails.

Provider pagination is not an atomic historical snapshot. A completed collection means its selected resource passes reached terminal pages; it does not assert a complete repository census or native evidence coverage. Duplicate stable IDs within a pass refuse conflicting facts rather than counting another record. On interrupted or explicit resumption, restart the unfinished resource from its first page in a new retained pass, preserving the preceding captures. Do not continue an old page number against a possibly shifted collection and call the result complete.

## Durable service behavior

The service owns provider reads and bounded background work; ordinary jobs, messages, imports and retained reads perform none. Collection has a distinct read-only capability and does not require a configured executable or an open review queue. Operator credentials stay private. Restore's provider hold applies before credential loading or collection workers, and recovery never bypasses it.

Enqueue commits a keyed, project/principal/worker-bound operation without waiting for GitHub. A short bounded wait can return a useful result directly; otherwise return its receipt. Immediate return and explicit longer waiting change only result collection, not action identity. Lost output recovers the original operation under current authorization. Cancellation of a waiter detaches it; explicit cancel stops further acquisition without deleting retained captures. Provider errors and rate limits preserve progress and expose a safe reason; resumption is explicit and uses the initiating principal and worker. Another administrator may inspect retained facts or cancel work, but cannot silently resume as the original actor. After restore rotates access, start a new deliberately selected collection under fresh authority; retained captures remain inspectable. Restart preserves committed pages, restarts an unfinished pass, and records each recovered operation revision in the same transaction as its recovery event. Transient local writer contention delays acquisition without stopping the service. Each write attempt retains the ordinary SQL deadline; a captured page remains bounded in memory while persistence retries, without another provider read or an orphaned running operation. Worker cancellation releases those retries and leaves committed captures available for restart. Fair scheduling and bounded pending work keep collection independent of review execution and ordinary coordination.

Preparation selects retained source facts deliberately. Existing destination metadata and revisions must be checked at preview/application; acquisition is not permission to overwrite newer PR facts. Missing facts and excluded unsupported source records remain visible as limitations. An AI-generated project map stays a proposal with source references until the selected import is applied.

## Operator and agent interfaces

Enable acquisition explicitly with `fcd --data-dir PRIVATE_DIRECTORY --history-collection [--github-token-file PRIVATE_FILE]`. The selected file supplies the GitHub token; omission permits public reads. No executable catalog or automatic repository discovery is needed. Without the flag, retained reads remain available and new collection returns `collection_unavailable`. A restored provider hold takes precedence over the flag and credential loading. Unexpected termination of the acquisition lane stops the service rather than accepting indefinitely unprocessed work.

Keep acquisition disabled on shared production installations until durable retained storage budgets and a retention policy are in place. Pending-operation and per-operation selection limits do not bound how much history a project or the installation retains over time.

The daemon installs the History catalog on startup even if acquisition stays disabled. Removing the flag does not reverse that catalog change. Before upgrading a retained installation, verify and keep a pre-upgrade backup with the exact build that can restore it. A return to the predecessor uses that recovery point, not the upgraded data directory or a newer backup, and does not include writes after the backup. See the [retained catalog cutover prerequisite](hosting.md#retained-catalog-cutover-prerequisite) and the [matching-build procedure](backups.md#operator-commands).

Use a project-write profile bound to the intended project and initiating worker:

```sh
fc history collect --pulls 18,19 --key selected-history
fc history collection COLLECTION_ID --wait 30
fc history pages COLLECTION_ID --limit 5
fc history export-page COLLECTION_ID PAGE_ID --output /private/history/page.json
fc history resume COLLECTION_ID --expect-revision REVISION --key resume-history
fc history cancel COLLECTION_ID --expect-revision REVISION --key cancel-history
```

`collect` waits at most two seconds by default; `--wait 0` returns the original compact receipt immediately. An explicit wait is 0–900 seconds. Retained `collection` reads default to immediate return; a nonterminal operation may be awaited without another enqueue, provider retry or acknowledgement. Changing the wait does not change the original action key. A host may background that same bounded command. Resume and cancel are local guarded actions and return directly. A detached or timed-out waiter never cancels the collection. Refused local read admission follows the shared [result-wait budget](agent-client.md#quiet-asynchronous-waiting), without another collection or provider call. Service shutdown also releases result waits. An accepted enqueue returns its original receipt after fresh authorization when shutdown detaches result collection; a failed authorization or caller cancellation retains the normal recovery error.

Page lists return five metadata summaries by default, at most 100 with an explicit limit. Follow the supplied cursor deliberately; it pins the initial upper sequence, so captures added later do not change that archive selection. No command automatically drains pages. Only `export-page` expands a chosen immutable capture. It writes a new private file atomically without replacing an existing file or symlink and returns its path, byte count and file SHA-256. The export contains normalized version-one source facts, original stable IDs and known timestamps; it is not the provider's full unknown-field response or an import document. Provider bodies never appear in ordinary operation or page-list output. Export failure leaves the server capture intact for a later deliberate read.

All HTTP routes below require current project write authority and explicit instance/project/worker binding. They use `/api/v1/projects/{project_id}/history/collections` as the base. Mutations require an explicit idempotency key; resume/cancel additionally require `expected_revision`.

| Method and suffix | Result |
| --- | --- |
| `POST` to the base path (no trailing slash), with `{pull_numbers}` | Useful terminal operation (200) within the selected wait, otherwise original receipt (202). |
| `GET /{collection_id}` | One current operation; optional `Prefer: wait=N`. |
| `POST /{collection_id}/resume` | Guarded local resume receipt. |
| `POST /{collection_id}/cancel` | Guarded local cancel receipt; captures remain retained. |
| `GET /{collection_id}/pages?limit=N&cursor=CURSOR` | One bounded metadata page. |
| `GET /{collection_id}/pages/{page_id}` | One explicitly selected capture, bounded to 8 MiB of facts plus envelope overhead. |

The enqueue route also accepts `Prefer: wait=N`. It defaults to two seconds; operation reads default to zero. The bound HTTP client budgets the selected wait plus ten seconds for POST enqueue and plus eight seconds for GET operation reads. The CLI adds another ten seconds to those command deadlines for service identity checks. A shorter caller or MCP host deadline still applies; the client can shorten the enqueue wait to leave room for the receipt. A pending operation receipt is not completion or permission to import anything. Bound MCP clients can enqueue, read, resume and cancel collections with the corresponding `history_collection_*` tools. The read and enqueue tools accept an explicit wait up to 50 seconds. `history_collection_pages` lists capture metadata, and `history_collection_capture_read` reads a selected source body within the 4 MiB tool result limit.

## Historical proof records

See the [historical proof records](records/history-collection.md) for the original test and qualification checkpoints. They do not establish current release or deployment status.
