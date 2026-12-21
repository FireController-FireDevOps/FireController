# Project roles

> Links labeled historical donor describe that source revision. They do not establish support or qualification for this checkout. Verify the current connected instance's tools before using those workflows.

## Implementation status

This release does not expose a project role-management API, `fc roles` commands, role MCP tools or a supported role setup workflow. Do not assign `contact` or `review-queue-owner` during onboarding or assume a named role grants access or receives notices. For current notification behavior, see [PR inbox notifications](review-notifications.md#one-owner-per-notice).

The [integration branch (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/review-source.md#integration-branch) describes donor-specific conflict and repeated-failure notices to an `integrator`. That history is not a built-in notice-routing promise for this checkout.

## Contact feed

The donor used a role-based contact feed for some notices. This checkout does not expose that role/feed setup; a historical reference here is not an availability claim.

## Addressing

Send a message to the exact active `recipient_worker_id` in the selected project. Role, project and job aliases (`role:NAME`, `project`, `job:JOB_ID`) are not supported message addresses. For a job handoff, read the job's current assignee, confirm the worker ID, and address that worker directly if the send is authorized. A note attached to a job is not a message or a wake.
