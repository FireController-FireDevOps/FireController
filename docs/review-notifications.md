# PR Inbox Notifications

> Links labeled historical donor describe that source revision. They do not establish support or qualification for this checkout. Verify the current connected instance's tools before using those workflows.

## Following and delivery

In this PR's checkout, a verified merge or close can send one lifecycle notice to the selected recipient for that PR. It does not fan out to owners of stacked children, and stored CI verdict or mergeability changes do not send inbox notices through that publication path. To check current CI, use the [retained required-CI assessment](review-ci.md); the read does not start provider work or grant merge authority.

Ordinary queue enrollment does not automatically make the acting worker a follower or guarantee later merge or close notices. This checkout records automatic following for bound actors when recording or updating Subagent reports. Imports, passive observation, reads and maintenance do not create follows.

Following is a notification preference, not PR ownership, work assignment, authorization or a review, CI or merge instruction. It does not enqueue a review or add an untracked PR to observation. Enroll a missing PR through the ordinary queue operation; enrollment and notification attribution are separate.

A verified lifecycle transition to merged or closed creates one durable Controller inbox message for the normal primary recipient (below). In the historical donor, a merge could also notify the merged PR's review owner and each distinct review owner of a directly stacked child which remains open and still based on that branch. A child must have a unique, same-repository recorded parent by branch identity; don't infer it from queue position or send to indirect descendants. The same worker gets one message even if several routes apply. A plain close does not fan out. The plain message identifies the PR number, title, terminal state and GitHub URL. The new observation, message, recipient receipt and event commit atomically. Repeated observations and exact retries do not duplicate messages; a later observed reopening followed by closure is a new transition. Initial unknown/already-terminal observations and historical imports establish a baseline without replaying old closures. No future messages are delivered to retired workers.

In the later donor, a finding routed to a PR sends one Controller message to that PR's normal primary recipient when the route is created (it needs a decision) and again whenever it is accepted without fix proof (it needs a fix). The acting worker is told too: routing or accepting is not fixing, and the receiving PR's own review lanes may already be closed, so no wait on it would surface the work. Rejections, fix proof and unassigned routes send nothing.

Controller messages use the ordinary inbox pending/unread discovery, selected-message reads and explicit seen/acknowledgment. Pending and unread views show the current attention projection described below. They are one-way notification roots and have no worker reply destination. Receipt changes do not change PR state, grant authority or mark review work complete. The [incoming feed](message-events.md) owns delivery and wait semantics; host wakeup remains a separate capability.

In the historical donor, when the controller's own CI read (the lifecycle source status publication, run on its schedule or forced by a GitHub webhook) moves an open PR's required-CI verdict to `success` or `failure` for a head, the PR's owner (below) gets one Controller message: "Required CI passed|failed on PR #N at head SHA", with the PR link. Pending and unknown verdicts stay quiet, as do unowned PRs. The message key is the repository, PR, head and result, so a repeated read, a cleared verdict read again, or a restart never sends the same head result twice; a rerun with the other result, or a new head, sends one new message. It is an ordinary inbox message. A configured host that supports wakeup can act on it through the [wake helper](worker-wake.md) or [remote MCP events](remote-mcp.md#events); inbox delivery alone does not wake an idle agent. It adds no polling, store or attention kind, and it is not a merge instruction; an active pinned CI wait still returns its own result.

In that donor workflow, a passed message adds GitHub's merge state from the same read: mergeable, still blocked (unresolved review conversations or another branch rule, so not ready to merge), merge conflicts, behind its base, or still a draft. Green CI alone is not merge readiness. When GitHub later first reports a head with passed required CI mergeable (CLEAN, UNSTABLE or HAS_HOOKS), for example after its last conversation is resolved, the owner gets one more message: "PR #N at head SHA: required CI passed and GitHub now reports it mergeable." Its key is the repository, PR and head, so it is sent at most once per head and never alongside a passed message that already said mergeable. Both read the merge state the lifecycle read already retains; nothing new is stored.

## One owner per notice

Ordinary PR notices target one worker. The following role and follower selection describes the historical donor; this checkout does not expose the role/feed setup. The merge fan-out and the later donor’s targeted route notices can reach additional distinct recipients as described above. If the project's `review-queue-owner` [role](project-roles.md) has an active holder, that worker gets it even if they muted the PR. That role-based route takes precedence over the per-PR following preference. Otherwise it goes to the PR's review owner: the live follower (`auto` or `follow`, not retired) whose explicit review work or deliberate follow is most recent. Each explicit action refreshes that follower's time, so ownership moves to whoever last worked the PR. Other followers get nothing, which keeps one event to one message and one wake. A review notice with neither goes to the `contact` role holder unless that worker muted the PR. A close for an unowned PR stays quiet. A merge can still notify a proven direct child's owner or the opt-in [contact feed](project-roles.md#contact-feed). An explicit request's stop notice still goes to its requester.

A generic Hosted stop for an operation whose recipient already got that operation's capture notice is not sent at all: the capture notice already asks for the action.

## Review results ready

This checkout does not publish a review-ready inbox notice when a native CLI or Hosted attempt finishes. Read the original operation for the evidence handle, then inspect the retained evidence, adjudication, and current PR readiness separately.

In the historical donor, completed attempts could publish an evidence-scoped ready notice. Do not wait for that notice in this checkout or treat a result as proof that its findings and fixes are complete.

## Capture needs attention (historical donor notice)

In the historical donor, a new native Hosted transition to `uncertain` with reason `hosted_finished_inventory_unproven` creates a durable inbox notice through the same participant, mute and retirement rules as ready results. The provider has finished, but the complete findings inventory cannot yet be verified. The notice identifies the original provider, admitted GitHub PR link and operation; it does not claim completion, supply findings/counts, free the reservation or grant another review.

In that donor, the capture-block transition and notice committed atomically. Original operation and reason identify the notice, so repeated observer passes, recovery reentry and restart cannot repeat it. A message failure rolls back the transition for normal original-action recovery. Ordinary waiting, cooldown, transient observation errors, CLI uncertainty and other reasons remain quiet. Deployment does not scan or notify historical blocks. In this checkout the transition records the operation state without sending a capture-block message. Read the [original operation status](review-operations.md#discovery-and-compact-status) for its retained reason and next action; after recovery, read that same operation and its evidence instead of waiting for a notice. An earlier notice, if present in retained history, remains a record of the block, not evidence that it is still pending.

## Review requests that stop

This checkout does not send a stopped-request inbox notice when native review work is held, failed or rate-limited. Inspect the original operation, its retained reason and the current PR before deciding whether anything needs action.

If the Hosted allowance reply wait expires without an attributable reply, the retained wait records `expired` with reason `no_reply`. It does not file a replacement or send the historical donor's stopped-request notice or `review_blocked` owner condition. Check CodeRabbit and normal current-head preflight before making at most one fresh request with a new key, and only if no wait or replacement is pending and the request is still authorized.

The historical donor committed a terminal notice with the stopped transition and used operation and recipient identity to deduplicate it. Those notice guarantees do not apply to this checkout.

## Review rounds changed

The rounds changes eligible for a notice are: the lane was closed, the lane was reopened (closed or used up, and now open again), or the limit was lowered to or below the rounds already taken or in progress. Raising an open lane's limit, lowering it while room remains, and clean-streak target changes stay quiet. The notice goes only to the eligible owner selected under the rules above. If there is no eligible owner, or if the selected owner made the change, no notice is sent. It states the change, the new limit and the rounds taken, and points to `reviews rounds read` for the current state. Use that command even when no notice arrives. The service enforces the current limits whether or not the notice has been read.

Rounds notices are attention of kind `rounds`, scoped to project, recipient, PR and lane: a newer one replaces an older pending one, so several edits before the worker reads its inbox leave one notice with the latest state. Inbox listings include this attention only when the request also sets `attention_rounds=true`; current CLI and MCP clients do, and older strict clients see these notices as plain Controller messages.

## Current inbox attention

The incoming pending and unread views omit superseded Controller notices before pagination. Direct messages and all message bodies, conversation history, delivery events and recipient receipts retain their original meaning. Superseding a notice does not mark it seen or acknowledged. The unfiltered inbox and selected-message reads still expose the original notice.

Terminal status is scoped to project, recipient and PR. The newer terminal observation replaces the older status. A verified reopen clears the previous terminal status from attention. Routine automatic review stops use that same scope plus their review channel. A newer routine stop replaces older ones, and verified closure retires routine stops for that PR. Explicit review stops, capture blocks and stops carrying evidence or obligations keep their original operation identity. An exact complete recovery or verified external-stop settlement clears only that operation's earlier stop and capture notices. Failure or ambiguous termination alone leaves them visible.

In the historical donor, when capture verification was still outstanding after a Hosted review slot was released, the capture notice represented that action. A generic release stop left pending only if the same recipient got the exact capture notice for that operation; the capture notice kept its own acknowledgment and settlement rules. In this checkout use the original operation status for outstanding capture verification. A CLI source recheck failure can count as routine if the review process never started. A Hosted standing-baseline failure can count as routine if it happened before trigger admission. Unknown dispatch and retained evidence preserve the stopped-request notice.

Retained evidence and routes continue to carry their own adjudication and fix obligations. A PR merge or finalization does not itself prove those obligations are complete. The historical donor used those facts to retire evidence and stopped-request notices from pending attention; do not rely on that notification flow here.

Backup inspection validates the attention projection's Controller-only ownership and restores it with the original inbox.

## Optional preference controls

No subscription step is needed for ordinary explicit work. The matching CLI does not accept `following`, `unfollow` or `follow`, and this release does not ship the donor preference API or corresponding MCP tools. Existing retained preferences and automatic attribution do not imply that workers can edit them. For a different installed release, use only the preference controls it advertises.

## Storage and proof

Current preferences use the separate `review_notifications` schema domain, without changing the immutable review-history version or rerunning its backfill. Backup inspection validates preference ownership, modes, revisions and timestamps; restore retains preferences. The source-status publication and inbox publisher own transition and per-recipient replay deduplication in the same transaction.

Focused tests cover verified transitions, unchanged/stale observations, initial terminal baselines, reopening, concurrent publication, muted/retired/uninvolved workers, atomic failure/retry, acting-worker following, automatic-authorizer exclusion, one-time manual seeding, revision/key/worker isolation and the historical donor’s CLI/MCP controls. These local tests do not establish installed rollout, real GitHub delivery latency or idle-chat wakeup.

Completion-notice tests exercise CLI and Hosted transitions, original provider/repository attribution despite current metadata changes, safe GitHub link construction, old-format notice preservation, retained CLI recovery across restart, exact replay, message-failure rollback, original-requester following, automatic participant routing, explicit mute/retirement, paginated same-project delivery, historical-import silence and standalone journals. They use authenticated local request paths and synthetic captures, without provider calls or installed-host qualification.
