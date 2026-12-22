---
name: firecontroller-reviews
description: Use an existing FireController connection to enroll or inspect PRs, run authorized reviews, adjudicate findings and retain fix evidence. Use for FireController review work; ordinary jobs/messages use firecontroller-use and installation uses firecontroller-onboard.
---

# FireController review tools

Use the supplied worker-bound connection and the project's existing authorization, review settings and workflow. Read [native review operations](references/operations.md) when entering review work or recovering missing operational context. It covers queue add/move, compact inspection, durable operation waits, finding decisions, finalization, allowance holds and independent Subagent results.

For stalled, failed or held work, read [operational recovery](references/recovery.md) before declaring the task blocked. It distinguishes original-operation collection, release-matched recovery of a released Hosted result, a fresh authorized request and the narrow order/file overrides. When asked to recover the original result, verify its immutable evidence and supported same-attempt route before spending another round; a fresh review is not that repair.

For new-PR Hosted/CLI review defaults, use `review_policy_read` with `include_effective_round_defaults: true`. Use `review_rounds_read` for an existing PR/channel, not project defaults. See [project review defaults](references/operations.md#project-review-defaults).

For project-wide hourly Hosted/CLI activity, use `reviews activity` / `review_activity_read`; no per-PR aggregation is needed. See [activity coverage](../../docs/review-activity.md) when interpreting totals or undated history.

For project or PR/channel activity without a known operation ID, read current status with the [review operations](../../docs/review-operations.md) tools; do not assume a durable watch is available.

For CI, use one background `fc reviews ci-wait` when you have a shell, rather than running polling subagents. Pin the known PR head and base, keep working, and use verified host completion delivery if available. Without a shell, use bounded MCP `wait_for_ci`. Neither a shell handle nor a bounded MCP wait is a durable wake. See [Waiting for CI](../../docs/ci-wait.md).

A PR is not done while its own findings are undecided or accepted without a fix, or findings routed to it from other PRs are open; a finalized review does not mean its fixes are in. Check review readiness, the findings ledger and incoming routes explicitly. Automated reviewers flag eagerly; fix what could realistically cause harm, keep fixes proportional, and follow the project's own fix policy (e.g. AGENTS.md). Give every decision a reason. `rejected` is for invalid or far-fetched findings. If a valid finding belongs to another configured PR, route the existing finding to that PR (`reviews route-create` / `review_finding_route`). The matching native decision tool accepts only `accepted` and `rejected`; do not mislabel a valid unresolved finding as rejected or assume `deferred` is writable. If the applicable safe disposition or receiver is unavailable, keep the finding open and record the outstanding work in the project’s job or handoff. Decide own findings with `reviews decide` / `review_finding_decide` and record their fixes with `reviews fix` / `review_finding_fix`; decide routes with `reviews route-decide` / `review_route_decide` and record their fixes with `reviews route-fix` / `review_route_fix`.

For retained planning and queue diagnostics, see [scheduling](../../docs/review-scheduling.md). This client does not expose the donor project automation and PR scheduling-pause controls.

This skill describes existing tool mechanics. It does not select project priorities, pipeline depth, merge authority or new review-train strategy. Those remain in the human's instructions and project workflow. Tool availability never authorizes a review request, allowance query, new grant or pause change. A project instruction to defer reviews remains in force.

Keep the original request/key and comparison identity after an unknown outcome. A posted trigger is not proof of execution, and a pending receipt is not completion. Use retained evidence and supported waits instead of duplicating provider actions or narrating repeated status reads. Finding decisions and fix references have distinct meanings; finalized counts remain attached to their original review.

The matching `review_evidence_read` takes `evidence_id`. The CLI and MCP built from this checkout share a 4 MiB encoded-response limit and do not support evidence paging or compact flags. If only the host display truncates a successful response, capture it to a private file and read it in bounded local sections. Redirecting cannot help when the encoded response exceeds the client limit. The [service's canonical evidence read](https://github.com/FireController-FireDevOps/FireController/blob/main/docs/review-controls.md#explicit-reads-and-stable-finding-identity) is a separate, project-scoped HTTP read requiring current project read permission and instance binding. Use it only through an approved reader with that same access. Otherwise retain the evidence ID, report the blocker and leave unread findings unadjudicated. Keep evidence private within the authorized project and preserve the original bytes in any authorized handoff.

For exact argument schemas, prefer discovered MCP tools or local operation help. Matching-release [execution](../../docs/review-execution.md), [evidence controls](../../docs/review-controls.md), [round controls](../../docs/review-round-controls.md) and [Subagent reviews](../../docs/subagent-reviews.md) own the contracts. Do not load all of them for an ordinary operation. Reuse relevant guidance already in context; reread only when missing or when the selected operation needs another reference.

Ordinary enrollment does not automatically follow a PR. Do not wait for a review-ready inbox notice in this checkout. Read the original operation for the evidence handle, then inspect retained evidence, adjudication and fixes explicitly. Deliberate follow/unfollow controls are not exposed by the matching release; see [PR inbox notifications](../../docs/review-notifications.md). Notifications grant no ownership or permission to merge.

## Fixing related findings

Review rounds can keep growing when related findings are fixed one at a time: the next round finds the neighbouring case, or a case the last fix created. When findings look related, or one stems from an earlier fix (including fixes from earlier rounds on the same PR), consider fixing the shared cause with the smallest change that covers the whole class, plus one test for the class, rather than patching each case. This is not a reason to refactor inside a reviewed PR. Track a known gap you will not fix now. Route an existing immutable finding with its evidence ID and finding index when the intended receiving PR is known; for a gap with no finding, use a scoped project job or handoff instead. Do not invent a finding or assume the job is automatically injected into subsequent review prompts.

## Stack updates

After a review fix, push only the PR you changed. Leave descendants on the recorded `parent_moved` hold rather than rebasing or pushing them after each fix. Restack the needed descendants once, as one batch, when the next PR is due for merge or its review requires the parent change. Each PR must pass required CI on its own new head before handoff. This avoids rerunning full CI across the stack after every fix.
