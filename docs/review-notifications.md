# PR Inbox Notifications

> Links labeled historical donor describe that source revision. They do not establish support or qualification for this checkout. Verify the current connected instance's tools before using those workflows.

## Following and delivery

In this PR's checkout, a verified merge or close can send one lifecycle notice to the selected recipient for that PR. It does not fan out to owners of stacked children, and stored CI verdict or mergeability changes do not send inbox notices through that publication path. To check current CI, use the [retained required-CI assessment](review-ci.md); the read does not start provider work or grant merge authority.

Ordinary queue enrollment does not automatically make the acting worker a follower or guarantee later merge or close notices. This checkout records automatic following for bound actors when recording or updating Subagent reports. Imports, passive observation, reads and maintenance do not create follows.

Following is a notification preference, not PR ownership, work assignment, authorization or a review, CI or merge instruction. It does not enqueue a review or add an untracked PR to observation. Enroll a missing PR through the ordinary queue operation; enrollment and notification attribution are separate.

A verified lifecycle transition to merged or closed creates one durable Controller inbox message only when the normal primary-recipient selection (below) finds an eligible worker. The plain message identifies the PR number, title, terminal state and GitHub URL. When published, the new observation, message, recipient receipt and event commit atomically. With no eligible recipient, the observation can still update retained PR state without publishing a message. Inspect the [retained PR state](review-workspace.md#retention-and-browser-behavior) in Reviews or with `reviews pull` (MCP `review_pull`), even when no notice arrives. Repeated observations and exact retries do not duplicate messages; a later observed reopening followed by closure is a new transition. Initial unknown/already-terminal observations and historical imports establish a baseline without replaying old closures. No future messages are delivered to retired workers.

Routing records the route event but sends no implicit worker message in this checkout. If the receiving worker must act, notify them explicitly. See [finding routes](review-routes.md#source-and-receiving-authority).

Controller messages use the ordinary inbox pending/unread discovery, selected-message reads and explicit seen/acknowledgment. Pending and unread views show the current attention projection described below. They are one-way notification roots and have no worker reply destination. Receipt changes do not change PR state, grant authority or mark review work complete. The [incoming feed](message-events.md) owns delivery and wait semantics; host wakeup remains a separate capability.

## One owner per notice

Ordinary lifecycle and rounds notices select one worker. The follower selector chooses the most recently updated non-retired `auto` or `follow` worker for the PR; a tie is broken by worker ID. Other followers get nothing. This is notification routing, not work ownership or permission. An instance with a recognized complete retained project-role ledger can apply the `review-queue-owner` role first, then use the unmuted `contact` fallback for eligible nonterminal notices after follower selection. This checkout does not expose donor role or contact-feed setup.

## Review results ready

This checkout does not publish a review-ready inbox notice when a native CLI or Hosted attempt finishes. Read the original operation for the evidence handle, then inspect the retained evidence, adjudication, and current PR readiness separately.

## Capture needs attention (historical donor notice)

In this checkout the transition records the operation state without sending a capture-block message. Read the [original operation status](review-operations.md#discovery-and-compact-status) for its retained reason and next action; after recovery, read that same operation and its evidence instead of waiting for a notice. An earlier notice, if present in retained history, remains a record of the block, not evidence that it is still pending.

## Review requests that stop

This checkout does not send a stopped-request inbox notice when native review work is held, failed or rate-limited. Inspect the original operation, its retained reason and the current PR before deciding whether anything needs action.

The first eligible Hosted allowance reply wait that expires without an attributable reply may file one replacement under normal preflight. The original expires with outcome `no_reply_reasked` and retains the replacement operation ID. If the re-ask also expires unanswered, it records `expired` / `no_reply` without another replacement. A refused replacement retains its refusal outcome; a selection in progress can grant the original wait one bounded grace interval instead. This checkout does not send the historical donor's stopped-request notice or `review_blocked` owner condition. Inspect the original wait and any replacement before making another request. Check CodeRabbit and normal current-head preflight before making at most one fresh request with a new key, and only if no wait or replacement is pending and the request is still authorized.

## Review rounds changed

The rounds changes eligible for a notice are: the lane was closed, the lane reopened with capacity to start another round (previously closed, completed, or out of capacity), or the limit was lowered to or below the rounds already taken or in progress. Reopening a closed lane when occupied work still fills its new limit retires the previous notice without sending a reopening notice. Raising an open lane's limit when room already remains, lowering it while room remains, and clean-streak target changes that do not reopen the lane stay quiet. The notice goes only to the eligible owner selected under the rules above. If there is no eligible owner, or if the selected owner made the change, no notice is sent. It states the change and points to `reviews rounds read` for the current state. A bounded reopening or lowered-limit notice includes the new total limit and rounds taken (used plus occupied capacity). A lane-closure notice omits both values; an unbounded reopening states that there is no round limit but omits the taken count. Read the selected PR/channel's round control and retained operations for the actual used count, bounds and occupied work. Use that command even when no notice arrives. The service enforces the current limits whether or not the notice has been read.

Rounds notices are attention of kind `rounds`, scoped to project, recipient, PR and lane: a newer one replaces an older pending one, so several edits before the worker reads its inbox leave one notice with the latest state. Inbox listings include this attention only when the request also sets `attention_rounds=true`; current CLI and MCP clients do, and older strict clients see these notices as plain Controller messages. A change can retire an older pending notice without a replacement, including when there is no eligible recipient.

## Current inbox attention

The incoming pending and unread views omit superseded Controller notices before pagination. Direct messages and all message bodies, conversation history, delivery events and recipient receipts retain their original meaning. Superseding a notice does not mark it seen or acknowledged. The unfiltered inbox and selected-message reads still expose the original notice.

Terminal status is scoped to project, recipient and PR. The newer terminal observation replaces the older status. A verified reopen clears the previous terminal status from attention.

For outstanding capture verification use the original operation status. This checkout does not send the donor's capture or stopped-request notices.

Retained evidence and routes continue to carry their own adjudication and fix obligations. A PR merge or finalization does not itself prove those obligations are complete.

Backup inspection validates the attention projection's Controller-only ownership and restores it with the original inbox.

## Optional preference controls

No subscription step is needed for ordinary explicit work. The matching CLI does not accept `following`, `unfollow` or `follow`, and this release does not ship the donor preference API or corresponding MCP tools. Existing retained preferences and automatic attribution do not imply that workers can edit them. For a different installed release, use only the preference controls it advertises.

## Storage and proof

Current preferences use the separate `review_notifications` schema domain, without changing the immutable review-history version or rerunning its backfill. Backup inspection validates preference ownership, modes, revisions and timestamps; restore retains preferences. The source-status publication and inbox publisher own transition and per-recipient replay deduplication in the same transaction.

Focused tests cover verified transitions, unchanged/stale observations, initial terminal baselines, reopening, concurrent publication, muted/retired/uninvolved workers, atomic failure/retry, acting-worker following, automatic-authorizer exclusion, one-time manual seeding, revision/key/worker isolation and the historical donor’s CLI/MCP controls. These local tests do not establish installed rollout, real GitHub delivery latency or idle-chat wakeup.
