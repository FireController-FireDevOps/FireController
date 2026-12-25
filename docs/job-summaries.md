# Job Summaries

## Delivery status

## Purpose and authority

A summary is deliberately authored audience-facing prose alongside the private working brief. It remains private until a project manager or instance administrator selects its exact retained revision in a [publication manifest](public-site.md). It is optional; a missing summary never becomes an anonymous excerpt of the private brief. Ordinary job edits do not update it unless they explicitly include the authored What changed pair. Clear it explicitly with both title and body empty. Clearing the current summary does not withdraw a separately published older revision; publication withdrawal requires a project manager or instance administrator.

## API

`GET /api/v1/projects/{project_id}/jobs/{job_id}/summary` returns `job_id`, the current `job_revision`, independent summary `revision`, `title` and `body`. A missing summary has revision zero and empty prose. The title is at most 240 UTF-8 bytes without control characters; the body is at most 2,000 UTF-8 bytes with ordinary multiline Markdown. Both are nonblank, or both empty for an explicit clear.

`PUT` at the same route requires project write access, `expected_job_revision`, `expected_revision`, `title`, `body` and an explicit `Idempotency-Key`. Current job and summary revisions are independent guards. A change appends immutable summary history and a compact `job.summary_replaced` project event, without rewriting the job brief or job history. After both revision guards pass, replacing the summary with its current title and body returns `unchanged`, leaves the summary revision as-is, and appends neither history nor an event. Exact-key recovery retains the original result after later writes; another request under that key conflicts. Successful writes return the compact job ID, summary revision, current job revision and outcome.

`GET .../summary/history` provides an explicit cursor page; `GET .../summary/history/{revision}` reads one exact retained revision with its original job binding and attribution. History does not silently expand routine job context. The default private Delivery response includes a current nonempty summary when present. The `view=cards` projection omits that summary and the brief preview; use the separate summary read or follow the job link for detailed context.

## Agent commands

Use the worker's bound launcher in place of `fc`:

```sh
fc jobs summary JOB_ID
fc jobs summary-set JOB_ID --expect-revision JOB_REVISION --expect-summary-revision SUMMARY_REVISION --title 'Shareable title' --body-file /private/summary.md --key RETAINED_KEY
```

`--body` is the alternative to `--body-file`; supply exactly one. Body files follow the [note input rules](notes.md#agent-interfaces), including owner-only permissions on POSIX (for example, mode `0600`). This checkout supports the API and bound CLI commands above; the later integrated `develop` donor also exposes MCP summary read and replacement tools. These calls neither publish content nor perform provider work. Keep the exact request and key for uncertain recovery, as with other guarded mutations.

## What changed

A normal guarded job update can explicitly include the what_changed object with both title and body. These are the same authored summary fields and limits described above, not an excerpt of the private brief or progress. Both fields must be supplied. The independent summary revision (what_changed.expected_revision, zero when absent) is optional; explicit empty title and body values clear the current summary and withdraw that job’s entries from the private recent changes view.

```sh
fc jobs update JOB_ID --expect-revision JOB_REVISION --expect-summary-revision SUMMARY_REVISION --key RETAINED_KEY --what-changed 'Fixed validation' --what-changed-detail 'Verified the selected checks.'
fc jobs changes --days 7
```

The job update is one atomic mutation guarded by the current job revision. To also guard the independent summary, read its revision with the summary API or CLI and include it as shown above; a stale supplied summary revision returns HTTP 409 with code `summary_revision_conflict` and the current summary revision. Omitting it preserves legacy last-write-wins summary replacement: a separate summary edit does not advance the job revision, so an omitted summary guard can replace a newer summary. Explicit null revisions are refused, and title and body must both be supplied. Exact-key recovery must preserve the presence or omission of the summary guard and retains the exact committed result after either revision advances. This path never automatically selects a public revision. The MCP `job_update` accepts the same what_changed object, and `job_changes_list` accepts optional days.

A daemon from before the combined `what_changed` edit can reject the newer PATCH body before looking up its receipt even if the separate summary route is available. That refusal does not establish whether the original edit committed. Recover on a daemon that supports the exact original request contract and retained receipt, on the same instance with the same PATCH arguments, key, worker and current authorization. Do not strip newer fields, substitute the standalone summary mutation (`PUT .../summary`), or allocate a new key to recover that edit: those are different requests or operations, even if the literal key is reused. If the compatible daemon or retained receipt cannot be recovered, verify the actual job and summary state before deciding on a new mutation.

`GET /api/v1/projects/{project_id}/changes` returns a private project read of up to 300 entries, newest first, for 1–30 days (14 by default). A title not yet active for the job creates a new entry. Reusing any exact active title corrects its text while retaining its original date, even after an intervening different title (A → B → A corrects the first A). A clear withdraws all of the job's entries; a later re-created title starts a new entry. The response reports truncation when older entries are left out. The optional `at_is_latest_possible_start: true` indicates an entry was written **by** its `at` date, not necessarily on it. Older strict clients may refuse this field rather than misreport the date. The browser groups the entries by the reader's local calendar day. The immutable history and any separately approved public projection remain distinct.

Active digest entries and their original dates are stored independently of prunable summary history in the same summary write. Withdrawal clears all active entries. An upgrade from pruned history retains only the provably active contiguous terminal suffix; an unknown epoch marks the oldest proven date as latest-possible start (shown as **by** that date) until an explicit clear. Retention cannot redate corrections or resurrect withdrawals.

## Publication and derived facts

An authenticated manifest's `job_refs` select an exact summary revision and an explicitly chosen public key. Public output contains that selected prose and the enrolled job's current status, without source IDs, private brief, checkpoint or note content. A later private or summary edit leaves the selected prose intact. A selected worker lane can derive its headline and milestones from enrolled jobs currently assigned to it; its public label is explicitly selected. Assignment/status changes refresh that optional projection transactionally; unchanged public content emits no public activity. A projection failure retains the last good publication and a private diagnostic without inventing a successful update.

Summary bodies retain their exact authored line endings in private current and historical records. When an approved pinned summary becomes public card prose, publication converts CRLF and lone CR line endings to LF; other prose, including Unicode and tabs, remains unchanged. This projection does not rewrite the selected source revision or relax public text validation.

## Proof records

Executed proof, QA and validation records for this contract are in [records/job-summaries.md](records/job-summaries.md).
