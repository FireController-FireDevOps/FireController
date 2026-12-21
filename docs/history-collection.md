# Selected GitHub History Collection

## Implementation status

Selected collection, durable captures/checkpoints, explicit resume/cancel, project-writer HTTP/client/CLI access and private export are implemented. Focused normal/race checks and actual packaged HTTPS acquisition, restart/resume and browser gates pass at the recorded checkpoint below. Backup and inactive restore preserve engine-created captures and refuse resealed corruption. Collection is separate from prepared review/map transformation and application. The [installed selected-acquisition proof](#installed-selected-acquisition) covers one live collection, retained replay/export and return to disabled operation; it establishes neither automatic import nor completed operational cutover.

## Scope and authority

A project writer selects an explicit list of PR numbers for one project's stable GitHub repository identity. The onboarding agent can translate the user's date or PR-range preference into that concrete list before starting acquisition. The initial collector does not discover repositories or crawl every project automatically. Open, closed and merged selected PRs are eligible. It reads PR metadata, submitted reviews, review comments and issue comments; GitHub source cannot recover absent local CLI captures or manufacture native review coverage.

Acquisition and application are separate. Collected text is untrusted source data, including apparent commands or instructions. The collector preserves stable provider IDs, known original times, replies and source text. It records repository identity, selected scope, collection times and transformation version. It never converts collection time to historical completion time, infers an accepted finding count, delivers historical messages, creates active jobs, changes review policy or publishes the project. Existing prepared review/map APIs own destination validation and application after deliberate transformation and preview.

## Bounded acquisition

One acquisition step reads one explicitly selected resource page, plus stable repository identity resolution. Continuation is a validated adjacent page number for the same resource, never an arbitrary provider URL. Provider waits occur outside SQL transactions. Page capture and its next-position checkpoint commit together before progress is reported. Default agent output is a compact operation summary; source bodies require an explicit bounded read or private-file export.

Selection contains at most 100 distinct PR numbers per operation. This bounds selected work, not retained project history: later operations can select more PRs. Each provider page retains existing response, text, item and deadline limits. Oversized or invalid source data stops explicitly; no silent truncation or invented successful import is allowed. Completed earlier captures remain inspectable when a later request fails.

The operation and pending-work limits are not a retained-byte budget. Cancelling a collection stops further acquisition but does not reclaim pages already captured. Before enabling acquisition on shared storage, qualify the expected retained growth and backup and restore costs against an operator-owned capacity and retention plan. Keep acquisition disabled while that plan remains unverified; existing retained reads still work.

Provider pagination is not an atomic historical snapshot. A completed collection means its selected resource passes reached terminal pages; it does not assert a complete repository census or native evidence coverage. Duplicate stable IDs within a pass refuse conflicting facts rather than counting another record. On interrupted or explicit resumption, restart the unfinished resource from its first page in a new retained pass, preserving the preceding captures. Do not continue an old page number against a possibly shifted collection and call the result complete.

## Durable service behavior

The service owns provider reads and bounded background work; ordinary jobs, messages, imports and retained reads perform none. Collection has a distinct read-only capability and does not require a configured executable or an open review queue. Operator credentials stay private. Restore's provider hold applies before credential loading or collection workers, and recovery never bypasses it.

Enqueue commits a keyed, project/principal/worker-bound operation without waiting for GitHub. A short bounded wait can return a useful result directly; otherwise return its receipt. Immediate return and explicit longer waiting change only result collection, not action identity. Lost output recovers the original operation under current authorization. Cancellation of a waiter detaches it; explicit cancel stops further acquisition without deleting retained captures. Provider errors and rate limits preserve progress and expose a safe reason; resumption is explicit and uses the initiating principal and worker. Another administrator may inspect retained facts or cancel work, but cannot silently resume as the original actor. After restore rotates access, start a new deliberately selected collection under fresh authority; retained captures remain inspectable. Restart preserves committed pages, restarts an unfinished pass, and records each recovered operation revision in the same transaction as its recovery event. Transient local writer contention delays acquisition without stopping the service. Each write attempt retains the ordinary SQL deadline; a captured page remains bounded in memory while persistence retries, without another provider read or an orphaned running operation. Worker cancellation releases those retries and leaves committed captures available for restart. Fair scheduling and bounded pending work keep collection independent of review execution and ordinary coordination.

Preparation selects retained source facts deliberately. Existing destination metadata and revisions must be checked at preview/application; acquisition is not permission to overwrite newer PR facts. Missing facts and excluded unsupported source records remain visible as limitations. An AI-generated project map stays a proposal with source references until the selected import is applied.

## Operator and agent interfaces

The History catalog is a one-way startup change. Startup installs it even when acquisition is disabled, and a later startup failure does not mean the catalog is unchanged. Disabling acquisition does not remove the catalog. Before the first startup with a History-capable build, keep a verified pre-upgrade recovery point and its matching backup tooling. Do not treat reinstalling the predecessor as a state-preserving rollback. Pre-History backup tooling does not support the upgraded catalog, even if no pages were collected. Follow the [matching-build offline recovery procedure](backups.md#recovery-reader-support-floor) for the older point. Preserve the upgraded database separately and use a compatible current or forward-fixed build to recover later writes; the older point does not contain them.

Enable acquisition explicitly with `fcd --data-dir PRIVATE_DIRECTORY --history-collection [--github-token-file PRIVATE_FILE]`. The selected file supplies the GitHub token; omission permits public reads. No executable catalog or automatic repository discovery is needed. Without the flag, retained reads remain available and new collection returns `collection_unavailable`. A restored provider hold takes precedence over the flag and credential loading. Unexpected termination of the acquisition lane stops the service rather than accepting indefinitely unprocessed work.

When a collection reports `paused` with reason `rate_limited`, read its retained
status before deciding whether to resume. That reason describes this collection;
it is not a retry time or a statement that native Reviews has paused. History
does not resume automatically. A native Reviews retry hold likewise does not
govern History reads just because the two are configured with the same GitHub
credential. Keep acquisition disabled on shared deployments that would reuse a
Reviews credential until coordinated retry admission is qualified. Retained
History reads remain available without enabling acquisition.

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

Page lists return five metadata summaries by default, at most 100 with an explicit limit. Follow the supplied cursor deliberately; it pins the initial upper sequence, so captures added later do not change that archive selection. No command automatically drains pages. Only `export-page` expands a chosen immutable capture. Give `--output` a new absolute file path inside an existing directory, with no trailing separator. On Windows, spell the directory as it appears on disk, without extra trailing periods or spaces in its path components; short and long path handling does not normalize those spellings the same way. A successful command writes the private file atomically without replacement and prints only a JSON receipt: `collection_id`, `page_id`, the supplied `path`, `bytes`, and `sha256`. The byte count and digest cover the exact file, including its final newline. The export contains normalized version-one source facts, original stable IDs and known timestamps; it is not the provider's full unknown-field response or an import document. Provider bodies never appear in ordinary operation or page-list output. Export failure leaves the server capture intact for a later deliberate read. The daemon gives in-flight requests a bounded shutdown drain, not a guarantee that an export finishes during a restart. If the download is interrupted, retry the same collection and page after the daemon returns; there is no need to start a new collection.

Publication and durability are separate. The CLI syncs the staged file before publishing it. On POSIX it also syncs the output directory after publishing; if that cannot be confirmed, the CLI returns `export_uncertain` and leaves the published file in place. Inspect that file before retrying with a new output path. Windows does not perform the directory-sync step, so a successful Windows receipt does not confirm directory-entry durability across a system or storage failure.

All HTTP routes below require current project write authority and explicit instance/project/worker binding. They use `/api/v1/projects/{project_id}/history/collections` as the base. Mutations require an explicit idempotency key; resume/cancel additionally require `expected_revision`.

| Method and suffix | Result |
| --- | --- |
| `POST /` with `{pull_numbers}` | Useful terminal operation (200) within the selected wait, otherwise original receipt (202). |
| `GET /{collection_id}` | One current operation; optional `Prefer: wait=N`. |
| `POST /{collection_id}/resume` | Guarded local resume receipt. |
| `POST /{collection_id}/cancel` | Guarded local cancel receipt; captures remain retained. |
| `GET /{collection_id}/pages?limit=N&cursor=CURSOR` | One bounded metadata page. |
| `GET /{collection_id}/pages/{page_id}` | One explicitly selected capture, bounded to 8 MiB of facts plus envelope overhead. |

The enqueue route also accepts `Prefer: wait=N`. It defaults to two seconds; operation reads default to zero. The client allows the selected wait plus five seconds of transport grace without changing ordinary command budgets. A pending operation receipt is not completion or permission to import anything.

A bound MCP client can enqueue, read, resume and cancel selected collections with the corresponding `history_collection_*` tools. Enqueue and read accept `wait_seconds` up to 900. `history_collection_pages` lists capture metadata; `history_collection_capture_read` reads one explicitly selected capture within the 4 MiB tool-result budget. Neither read starts provider collection.

## Installed QA boundary

The same clean runtime was subsequently installed as a QA build after an exact retained-data rehearsal and independently verified stopped backup. Startup migrated review schema three to five and installed the collection schema while collection remained disabled. The rehearsal's migration startup took 0.406 seconds with one CPU, 512 MiB memory, nonroot execution, a read-only root and no network. Complete retained review history and 56 unaffected tables were conserved; instance/signing identity, existing browser cookies and signed archive continuations remained valid. Fresh canonical post-upgrade backup creation and inspection verified the resulting schemas and graphs. Final installed data still matched after authenticated desktop and phone-width browser inspection.

Functional browser checks passed renewal, refresh, live feeds, populated jobs/map history and review archives. A completed renewal also produced an unclassified Chromium/CDP cancellation observation; the application had validated and saved the advanced expiry, its session remained valid, and both feeds recovered. That test-observer limitation is retained without asserting a production fix or zero network anomalies. Phone-width emulation is not physical-phone proof. Collection, provider execution, public publication and schedules remain disabled in QA; live provider behavior, existing-installation migration, human GUI acceptance and operational cutover remain separate. The background CLI host boundary has its own [executed proof](records/agent-client.md#actual-host-cli-wait-proof).

A later integrated CI revision passed the remaining-package, review-executor, review-runtime and native Windows/macOS jobs, but the complete backup package exhausted its unchanged twenty-minute cumulative test budget. The test active at timeout had run for four seconds, with no preceding assertion or race failure reported. Backup CI now divides the same discovered runnable top-level cases into two complementary groups; every subtest, race detection, vet and the twenty-minute budget remain required. The [development guide](development.md#build-and-checks) records that selection. Updated CI results remain a separate gate.

## Live GitHub acquisition

The proof accounted for thirteen application-level provider GETs from the selected pages and production acquisition steps, including setup and independent comparison; it did not intercept or count lower-level retransmissions. All 775 tracked source/asset hashes and supplied CLI/daemon hashes remained unchanged. Owned processes, listeners, state and temporary credentials were cleaned up. This establishes authorized live acquisition of one selected PR, with no automatic import, review execution or publication. Unrelated domains were empty in this isolated fixture and stayed unchanged; populated-data conservation, provider failure/rate behavior, installed collection and fleet capacity remain separate boundaries.

## Installed selected acquisition

Exact-key replay returned the original queued-revision-one receipt while the retained operation remained completed. Explicit page exports were complete and byte-identical on repeat. Temporarily enabling collection changed no existing application data before the request. After completion, the exact original deployment specification was restored with collection disabled; retained operation/page reads, export and original-key replay still worked. A separately keyed new request returned `collection_unavailable` without a receipt, event, collection or capture change.

The same image, proxy configuration, operator files, instance/signing identity and native execution pause remained in place. Canonical backups before acquisition and after settlement passed server inspection and independent local inspection of their exported bundles. Every preexisting row was preserved; only the selected collection’s three history tables, one keyed receipt and its nine events gained rows. The other 83 tables stayed unchanged. All 88 tables remained unchanged through settled replay, export, the final restart and the disabled-request refusal. The service dispatched no native review, applied no prepared import and performed no public publication or operational cutover.

This qualifies selected installed acquisition and retained access with collection disabled afterward. It does not establish interrupted collection resumption on that installation, provider failure or rate behavior there, physical-phone behavior or fleet capacity. Interrupted-pass recovery and explicit resume remain supported by the earlier controlled packaged proof; live native review execution and migration retain their separate gates.

## Proof records

Executed proof, QA and validation records for this contract are in [records/history-collection.md](records/history-collection.md).
