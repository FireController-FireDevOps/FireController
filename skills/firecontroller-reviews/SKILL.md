---
name: firecontroller-reviews
description: Use an existing FireController connection to enroll or inspect PRs, run authorized reviews, adjudicate findings and retain fix evidence. Use for FireController review work; ordinary jobs/messages use firecontroller-use and installation uses firecontroller-onboard.
---

# FireController review tools

Use the supplied worker-bound connection and the project's existing authorization, review settings and workflow. Read [native review operations](references/operations.md) when entering review work or recovering missing operational context. It covers queue add/move, compact inspection, durable operation waits, finding batches, finalization, allowance holds and independent Subagent results.

For stalled, failed or held work, read [operational recovery](references/recovery.md) before declaring the task blocked. It distinguishes original-operation collection, release-matched recovery of a released Hosted result, a fresh authorized request and the narrow order/file overrides. When asked to recover the original result, verify its immutable evidence and supported same-attempt route before spending another round; a fresh review is not that repair.

For new-PR Hosted/CLI review defaults, use `review_policy_read` with `include_effective_round_defaults: true`. Use `review_rounds_read` for an existing PR/channel, not project defaults. See [project review defaults](references/operations.md#project-review-defaults).

For project-wide hourly Hosted/CLI activity, use `reviews activity` / `review_activity_read`; no per-PR aggregation is needed. See [activity coverage](../../docs/review-activity.md) when interpreting totals or undated history.

For newly created automatic requests or project/PR/channel activity without a known operation ID, use `reviews watch` / `wait_for_reviews`; load [quiet review activity watch](../../docs/review-operations.md#quiet-review-activity-watch) for initial snapshot, separate event cursor and host-delivery limits.

For CI, use one background `fc reviews ci-wait` when you have a shell, rather than running polling subagents. Pin the known PR head and base, keep working, and use verified host completion delivery if available. Without a shell, use bounded MCP `wait_for_ci`. Neither a shell handle nor a bounded MCP wait is a durable wake. See [Waiting for CI](../../docs/ci-wait.md).

A PR is not done while its own findings are undecided or accepted without a fix, or findings routed to it from other PRs are open; a finalized review does not mean its fixes are in. `ci-wait` / `wait_for_ci` and single-PR `reviews watch` / `wait_for_reviews` report them as `own_undecided_findings`, `own_pending_fixes` and `incoming_routes_pending`, each with a matching `_action` line.

Check them after every fix push and before reporting a round as done, and check that the next allowed round is queued or that you know why not.

How to decide a finding:

- **Accepted:** only when you will fix it here. Automated reviewers flag eagerly; fix what could realistically cause harm, keep fixes proportional, and follow the project's own fix policy (e.g. AGENTS.md).
- **Rejected:** invalid or far-fetched findings.
- **Routed:** a valid finding still needs fixing and you won't fix it here. Route it (`reviews route-create` / `review_finding_route`); leave it unassigned unless the PR that should fix it is obvious. Unassigned is normal, so don't stop to pick a target.
- **Deferred:** only for a decision that a valid finding isn't worth fixing at all; it is closed and never blocks the PR. High and critical findings are never deferred, and FireController refuses it.

Give every decision a reason. Decide own findings with `reviews decide` / `review_finding_decide` and record their fixes with `reviews fix` / `review_finding_fix`; decide routes with `reviews route-decide` / `review_route_decide` and record their fixes with `reviews route-fix` / `review_route_fix`.

For optional automatic Hosted scheduling or pausing new reviews on a PR, load [scheduling controls](../../docs/review-scheduling.md). These are explicit project/PR controls, separate from ordinary requests and worker pauses.

This skill describes existing tool mechanics. It does not select project priorities, pipeline depth, merge authority or new review-train strategy. Those remain in the human's instructions and project workflow. Tool availability never authorizes a review request, allowance query, new grant or pause change. A project instruction to defer reviews remains in force.

Keep the original request/key and comparison identity after an unknown outcome. A posted trigger is not proof of execution, and a pending receipt is not completion. Use retained evidence and supported waits instead of duplicating provider actions or narrating repeated status reads. Finding decisions and fix references have distinct meanings; finalized counts remain attached to their original review.

Read large evidence in pages: `review_evidence_read` with `finding_from`/`finding_limit` and `compact: true` keeps each result under host tool-output limits, while the default read stays the full stored text. To hand findings to helpers or scripts, write them to a file (for example `fc reviews evidence EVIDENCE_ID > file`) instead of retyping finding text. Redirecting addresses host display truncation, not the typed clients’ 4 MiB encoded-response limit. If an authorized direct reader is available, use the [project-scoped HTTP evidence read](../../docs/review-controls.md#explicit-reads-and-stable-finding-identity) with current project read permission and instance binding, and keep the result private. Otherwise retain the evidence ID and leave unread findings unadjudicated.

For exact argument schemas, prefer discovered MCP tools or local operation help. Matching-release [execution](../../docs/review-execution.md), [evidence controls](../../docs/review-controls.md), [round controls](../../docs/review-round-controls.md) and [Subagent reviews](../../docs/subagent-reviews.md) own the contracts. Do not load all of them for an ordinary operation. Reuse relevant guidance already in context; reread only when missing or when the selected operation needs another reference.

Ordinary explicit PR work automatically follows review-ready and PR merge/close inbox notices. Use a review-ready notice’s original evidence handle (the listed `attention.evidence_id`, never an ID copied from a cut preview) to inspect the result; it does not mean adjudication or fixes are complete. For deliberate follow/unfollow preferences, read [PR inbox notifications](../../docs/review-notifications.md); preferences belong only to the bound worker and an explicit mute survives later work. Notifications grant no ownership or permission to merge.

## Working through a Hosted review

Your project's own rules win over these.

- **While one is running,** prepare fixes locally and push them after it finishes. A push changes the head, and the provider can drop the review.
- **When it finishes,** read every unresolved thread, current and outdated, on all pages, plus the latest summary, before judging CI. Check findings that appear only in the summary or outside the diff too.
- **Resolve a thread** once its fix is in, or once a decision not to fix it here is recorded. An accepted finding stays open until its fix lands. Leave threads people wrote for them to close.
- **Don't comment in CodeRabbit's threads.** Comments use up an hourly chat limit the whole account shares, and FireController needs it to ask about allowance.
- **Ask for another full review** only when current findings are handled and none is running or rate limited. Handle requests already posted before asking for new ones.
- **With several PRs waiting,** work from the front of the stack in each available channel. A round limit is a maximum, not a target.
- **Don't hold a PR in draft to wait for CI.** Mark it ready when the work is finished; reviews and CI run side by side.
- **When told to finish and close a PR's reviews,** close its lanes before pushing the last fix, or that push can start another round.
- **Say "N more reviews",** or "N more after this" while one is pending. "More" never includes the pending one.

## Fixing related findings

Review rounds can keep growing when related findings are fixed one at a time: the next round finds the neighbouring case, or a case the last fix created. When findings look related, or one stems from an earlier fix (including fixes from earlier rounds on the same PR), consider fixing the shared cause with the smallest change that covers the whole class, plus one test for the class, rather than patching each case. This is not a reason to refactor inside a reviewed PR. Record a known gap you will not fix now in FireController rather than leaving it to be found again: route the finding to the PR that should fix it (or unassigned), or add a route entry with `reviews route-add` / `review_route_create` for a gap with no finding behind it. CLI reviews of that PR are told about these, so they stop re-reporting them.

## Stack updates

After a review fix, push only the PR you changed. Leave descendants on the recorded `parent_moved` hold rather than rebasing or pushing them after each fix. Restack the needed descendants once, as one batch, when the next PR is due for merge or its review requires the parent change. Each PR must pass required CI on its own new head before handoff. This avoids rerunning full CI across the stack after every fix.
