# From worker creation to retirement

## Invariants

- **TESTED** Retrying a spawn with the same request and key returns the existing worker and launch. [TestWorkerSpawnProvisionClaimAndReplay](../../../internal/jobs/worker_spawn_test.go)
- **TESTED** A primary job selects resume context without limiting assignments. [TestPrimaryFocusIndependentLifecycleAndAssignment](../../../internal/jobs/primary_test.go)
- **TESTED** A worker pause leaves its jobs and permissions intact. [TestWorkerPauseIndependentLifecycleAndQuietReads](../../../internal/jobs/worker_pause_test.go)
- **TESTED** Retirement transfers pending messages in the same transaction and wakes the recipient. [TestWorkerRetirementForwardsPendingMessagesAndWakesRetirer](../../../internal/server/worker_retirement_peer_test.go)

## Has the worker started?

A project writer can [spawn a worker](../../worker-wake.md#spawn-a-worker), set its standing brief, assign an active job or create one, and queue a chat in one request. The project and permanent worker ID identify the worker even after a rename. A [role brief](../../worker-role.md) explains the work. A [named role](../../project-roles.md) routes messages. Permissions come from the connection.

| Milestone | What is known |
| --- | --- |
| Queued | The assignment exists. The opted-in helper on the named host has up to an hour to claim the launch. |
| Claimed | One helper owns the launch. It checks the assignment and opens the project's main checkout. The worker creates its own worktree for edits. |
| Started | The runtime acknowledged the chat. A claimed launch with no result after two minutes becomes unknown. Check for a live chat before replacing it. |
| Startup receipt | The worker reached FireController and matched its self-claimed host and runtime. The default reminder deadline is ten minutes from queueing. |

A launch can succeed before the worker reads its job. Check the job's progress for evidence that work has begun. [TestWorkerLaunchHostDelivery](../../../tools/wake/worker_spawn_test.go)

## Work, pause and handoff

Resume from [current job state](../../job-state.md), including open checklist items and notes. Changing job status leaves the primary selection intact. Reassignment clears that selection for the old worker. Pausing the worker suppresses [wakes](inbox-and-wakes.md) while jobs, messages and review execution continue independently.

Before [retirement](../../worker-retirement.md), complete or reassign open jobs, including parked jobs, and clear pending notes on the worker and its jobs. Pending messages move unread with the same IDs and threads to the retiring actor. Self-retirement or a caller without a worker needs a different active project contact when forwarding is required. Without a destination nothing moves.

Acknowledged history stays with the original ID. Restoring the worker leaves forwarded messages with their new recipient. The host helper can archive an enrolled local Codex chat once no visible active worker claims it, and undo its own archive on restore. [TestCodexRetirementAndRestoreAcrossPolls](../../../tools/wake/chat_retirement_test.go)

See [decisions D02, D05 and D13](../../decisions.md) and [B15 and B21](../../behaviour-register.md).
