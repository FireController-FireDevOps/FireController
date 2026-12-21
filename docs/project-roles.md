# Project roles

> Links labeled historical donor describe that source revision. They do not establish support or qualification for this checkout. Verify the current connected instance's tools before using those workflows.

## Implementation status

The role store with history, its API, typed client, `fc roles`, MCP tools, role and job message addresses, notice routing and the browser roles panel on a worker's details are implemented.

## Contract

A role is a named responsibility in one project that points at one worker. Messages and notices addressed to the role reach whoever holds it now, so moving a responsibility is one change. This checkout documents built-in notice routing for these two roles:

- `contact` receives messages sent to `project` and review notices for a PR nobody owns. It is normally the project's coordinator.
- `review-queue-owner` receives every review notice in the project (see [PR inbox notifications](review-notifications.md#one-owner-per-notice)).

The [integration branch (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/review-source.md#integration-branch) describes donor-specific conflict and repeated-failure notices to an `integrator`. That history is not a built-in notice-routing promise for this checkout; the name can still be used as an ordinary role address.

Any other lowercase slug (a letter, then letters, digits or hyphens, at most 63) works as an address. A project has at most 64 roles.

`project_roles` (domain `project_roles` v1) holds the current pointer per role. `project_role_history` keeps every change with its revision, worker, acting principal and worker, and time. A NULL worker is a vacant role.

### API

- `GET /api/v1/projects/{project_id}/roles` (read) returns `{project_id, items}`. Each item is `{role, worker_id, state, revision, updated_at}`. State is `held`, `vacant` or `vacant_holder_retired`. A retired holder keeps its `worker_id` so the gap is visible.
- `PUT /api/v1/projects/{project_id}/roles/{role}` (write, `Idempotency-Key` required) takes `{expected_revision, worker_id}`. A new role starts at revision 0. `worker_id` must be an active worker of the project, or empty to vacate. A revision conflict returns `409 role_revision_conflict` with `current_revision`. Setting the current holder again is unchanged.
- `GET /api/v1/projects/{project_id}/roles/{role}/history` (read, `limit`, `cursor`) pages the changes newest first.

### Addressing

`POST /messages` accepts these `recipient_worker_id` values besides a worker ID:

- `role:NAME` delivers to the role's holder.
- `project` is short for `role:contact`.
- `job:JOB_ID` delivers to the job's current assignee.

The message is stored to the resolved worker, so wakes and receipts work as usual, and the send receipt names it in `recipient_worker_id`. Nothing is sent when the role is vacant or its holder retired (`409 no_role_holder`), the job is unassigned (`409 job_unassigned`) or missing (`404`). A paused holder still receives: pause stops new work, not messages. Messaging a job is the way to hand off or ask about it. A job note wakes nobody.

### Contact feed

Project managers can set [`settings.contact.feed`](settings.md) to `on` for inbox notices with normal wakes, or `quiet` for inbox notices without wakes. The default is `off`. FireController resolves the contact at publication and creates no backlog for a vacancy.

- A watched branch turning red produces one notice with the branch and failed checks. A changed failure set replaces it. A green head or removing the branch from the watched list withdraws it. The operators continue to receive [instance health alerts](instance-health.md#watched-branch-ci) under their own policy.
- A verified merge of a queued PR produces one notice when its actual merge base is in the project's explicit watched branch list. The feed skips first observations of already-terminal PRs and applies the contact's explicit PR mute. Existing review or operator delivery to the contact takes precedence for the same transition.
- The ordinary [job blocker](job-state.md#blocker-notices) and [project address](#addressing) routes continue to deliver under their existing policy.

The [inbox wake digest (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/worker-wake.md#wake-rule) and [agent inbox summary (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/agent-client.md#agent-inbox-summary) group pending feed notices by branch, with an overflow count. The wake helper, its startup scan, inbox reminders and hosted MCP wakes exclude quiet feed notices. Ordinary inbox reads include them.

### Retirement

Retiring a worker does not move its roles. They show as `vacant_holder_retired`, and in the same transaction the contact holder gets one Controller notice listing them. No notice is sent when the retired worker was the contact itself or no contact is set.

### Surfaces

- CLI: `fc roles list`, `fc roles set NAME WORKER_ID --expect-revision N`, `fc roles set NAME --vacate --expect-revision N` and `fc roles history NAME`.
- MCP: `project_roles_list`, `project_role_set` and `project_role_history`.
- Browser: a worker's details page lists the project's roles with their state. It moves a role to that worker, vacates one the worker holds, or assigns a new role by name.

Onboarding sets `contact` for a new project. Holding a role is routing, never authorization.
