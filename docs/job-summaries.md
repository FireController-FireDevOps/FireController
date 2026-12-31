# Job Summaries

## Delivery status

## Purpose and authority

A summary is deliberately authored audience-facing prose alongside the private working brief. It remains private until a project manager or instance administrator selects its exact retained revision in a [publication manifest](public-site.md). It is optional; a missing summary never becomes an anonymous excerpt of the private brief. Ordinary job edits do not update it. Clear it explicitly with both title and body empty. Clearing the current summary does not withdraw a separately published older revision; publication withdrawal requires a project manager or instance administrator.

## API

`GET /api/v1/projects/{project_id}/jobs/{job_id}/summary` returns `job_id`, the current `job_revision`, independent summary `revision`, `title` and `body`. A missing summary has revision zero and empty prose. The title is at most 240 UTF-8 bytes without control characters; the body is at most 2,000 UTF-8 bytes with ordinary multiline Markdown. Both are nonblank, or both empty for an explicit clear.

`PUT` at the same route requires project write access, `expected_job_revision`, `expected_revision`, `title`, `body` and an explicit `Idempotency-Key`. Current job and summary revisions are independent guards. A change appends immutable summary history and a compact `job.summary_replaced` project event, without rewriting the job brief or job history. After both revision guards pass, replacing the summary with its current title and body returns `unchanged`, leaves the summary revision as-is, and appends neither history nor an event. Exact-key recovery retains the original result after later writes; another request under that key conflicts. Successful writes return the compact job ID, summary revision, current job revision and outcome.

`GET .../summary/history` provides an explicit cursor page; `GET .../summary/history/{revision}` reads one exact retained revision with its original job binding and attribution. History does not silently expand routine job context. The default private Delivery response includes a current nonempty summary when present. The `view=cards` projection omits the summary and the brief preview; use the summary read above or the job link instead.

## Agent commands

Use the worker's bound launcher in place of `fc`:

```sh
fc jobs summary JOB_ID
fc jobs summary-set JOB_ID --expect-revision JOB_REVISION --expect-summary-revision SUMMARY_REVISION --title 'Shareable title' --body-file /private/summary.md --key RETAINED_KEY
```

`--body` is the alternative to `--body-file`; supply exactly one. Body files follow the [note input rules](notes.md#agent-interfaces), including owner-only permissions on POSIX (for example, mode `0600`). MCP exposes `job_summary_read` and `job_summary_set` with the same guards. These calls neither publish content nor perform provider work. Keep the exact request and key for uncertain recovery, as with other guarded mutations.

## What changed

The website's What changed page is a daily digest built from these summaries. It uses no AI and shows no review results. Agents write each entry in the same request that updates the job: `what_changed` with `title`, `body` and `size` on the [job edit](job-state.md#one-working-record), or CLI `jobs update --what-changed TITLE --what-changed-detail TEXT --change-size big`. To avoid overwriting a summary someone else changed, also send `what_changed.expected_revision` (CLI `--expect-summary-revision N`) with the `summary_revision` a job read returns (0 when there is none); a summary that has moved on is refused with `summary_revision_conflict` (409) and its `current_revision`. Without it, only the job revision guards the edit. Write it once the change is live, in plain words for the people who use the project, and leave out work they won't notice.

### Big, small or nothing

Every job that is [done](job-finish.md#done-or-dropped) picks one `size`:

- `big`: people will use it or notice it. It is shown in full, so it needs a body.
- `small`: a one-line title, folded under **Smaller changes** for its day. It needs no body.
- `none`: nothing to see, such as internal work. Sent alone. It also withdraws the entries the job had.

A new title without a size is refused (`409 change_size_required`). The coordinator looks over the picks with each release and moves the ones that are off: the same title with only the other size moves the entry and leaves its text and date alone. A small entry without a body needs one to become big (`409 change_body_required`). Entries from before sizes existed are big until the coordinator sorts them.

### How entries are kept

- A title not yet active for the job adds an entry, dated when it was written. Reusing any exact active title corrects its text and keeps the original date, even after an intervening different title (A → B → A corrects the first A). After a clear, reusing that title starts a new entry.
- Both fields empty withdraw all of that job's entries. The active digest entries, their original dates and latest text are stored with the summary write, independently of the prunable summary archive. Replacing the current summary with a different title does not remove earlier active entries; retention does not move their dates or revive withdrawals.
- When upgrading older pruned history, only the contiguous terminal sequence can prove which titles remain active. A retained clear or revision one proves original dates; otherwise the oldest proved date is a latest-possible start, shown as **by** that date. Earlier pre-gap content might have been withdrawn and is not revived. Even a newly seen title remains uncertain in this epoch until an explicit clear.
- `job_summary_set` writes the same record. A title it adds is big, and a correction keeps the entry's size.

A daemon from before the combined `what_changed` edit accepts the separate summary route but can reject the newer PATCH body before looking up its receipt. That rejection says nothing about whether the original edit committed. Recover on a daemon that supports the exact original request contract and retained receipt, on the same instance, with the same PATCH arguments, key, worker and current authorization. Do not strip newer fields, substitute `PUT .../summary` or `job_summary_set`, or allocate a new key to recover that edit: those are different requests or operations, even if the literal key is reused. If the compatible daemon or retained receipt cannot be recovered, verify the actual job and summary state before deciding on a new mutation.

`GET /api/v1/projects/{project_id}/changes` needs project read access and returns `project_id`, `days` and `items` of `{job_id,title,body,at}` (with `size` when the request has the header `X-FC-Job-Closing: 1`; optional `at_is_latest_possible_start: true` means written **by** that date, not necessarily on it), newest first. `days` is 14 unless set from 1 to 30. At most 300 entries are returned, with `truncated: true` when older ones are left out. The page groups them by the reader's own calendar day. Agents read the same list with `fc jobs changes` or MCP `job_changes_list`. Clients must understand the optional certainty flag; an older strict client may reject a response containing it rather than treating an upper bound as an exact date.

The signed-in Project page requests `view=headlines`. It gets the first three big changes from that same bounded digest, with empty bodies and without a truncation flag. The full What changed page keeps its own read and cache entry. The project feed refreshes both when a summary changes; an open page also rereads every five minutes, so entries leave when their days run out, and stops once access ends.

## Publication and derived facts

An authenticated manifest's `job_refs` select an exact summary revision and an explicitly chosen public key. Public output contains that selected prose and the enrolled job's current status, without source IDs, private brief, checkpoint or note content. A later private or summary edit leaves the selected prose intact. A selected worker lane can derive its headline and milestones from enrolled jobs currently assigned to it; its public label is explicitly selected. Assignment/status changes refresh that optional projection transactionally; unchanged public content emits no public activity. A projection failure retains the last good publication and a private diagnostic without inventing a successful update.

Summary bodies retain their exact authored line endings in private current and historical records. When an approved pinned summary becomes public card prose, publication converts CRLF and lone CR line endings to LF; other prose, including Unicode and tabs, remains unchanged. This projection does not rewrite the selected source revision or relax public text validation.

## Proof records

Executed proof, QA and validation records for this contract are in [records/job-summaries.md](records/job-summaries.md).

For active jobs the signed-in Project page asks for `view=latest` with work details. Each page keeps its normal ID cursor and reports the number of candidates in `page_count`. It returns only the five most recently moved jobs, preserving ID order on ties and leaving unused progress, blocker and approval text empty. Project combines up to five pages as before, using the counts for the link to all active jobs.
