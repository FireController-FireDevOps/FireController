# Project roles

## Implementation status

The role store with history, its API, typed client, `fc roles`, MCP tools, role and job message addresses, notice routing and the browser roles panel on a worker's details are implemented.

## Contract

A role is a named responsibility in one project that points at one worker. Messages and notices addressed to the role reach whoever holds it now, so moving a responsibility is one change. These roles have built-in meaning:

- `coordinator` is the worker that runs the project for its user. It receives messages sent to `coordinator` and review notices for a PR nobody owns. It also hears, with the PR's review owner, when a PR conflicts with the [integration branch](review-source.md#integration-branch).
- `review-queue-owner` receives every review notice in the project (see [PR inbox notifications](review-notifications.md#one-owner-per-notice)).

Any other lowercase slug (a letter, then letters, digits or hyphens, at most 63) works as an address. A project has at most 64 role names, vacant ones included: vacating a role does not free its name.

`project_roles` (domain `project_roles` v2) holds the current pointer per role. `project_role_history` keeps every change with its revision, worker, acting principal and worker, and time. A NULL worker is a vacant role.

### API

- `GET /api/v1/projects/{project_id}/roles` (read) returns `{project_id, items}`. Each item is `{role, worker_id, state, revision, updated_at}`. State is `held`, `vacant` or `vacant_holder_retired`. A retired holder keeps its `worker_id` so the gap is visible.
- `PUT /api/v1/projects/{project_id}/roles/{role}` (write, `Idempotency-Key` required) takes `{expected_revision, worker_id}`. A new role starts at revision 0. `worker_id` must be an active worker of the project, or empty to vacate. A revision conflict returns `409 role_revision_conflict` with `current_revision`. Setting the current holder again is unchanged.
- `GET /api/v1/projects/{project_id}/roles/{role}/history` (read, `limit`, `cursor`) pages the changes newest first.

### Addressing

`POST /messages` accepts these `recipient_worker_id` values besides a worker ID:

- `role:NAME` delivers to the role's holder.
- `coordinator` is short for `role:coordinator`. The old address `project` has no special meaning. A project can assign `contact` like any other custom role.
- `job:JOB_ID` delivers to the job's current assignee.

The message is stored to the resolved worker, so wakes and receipts work as usual, and the send receipt names it in `recipient_worker_id`. Nothing is sent when the role is vacant or its holder retired (`409 no_role_holder`), the job is unassigned (`409 job_unassigned`) or missing (`404`). A paused holder still receives, and the receipt [tells the sender](worker-pause.md#what-senders-are-told). A reply keeps its conversation, not its recipient: `role:NAME` or `job:JOB_ID` goes to whoever holds it now, so use the worker's own ID to answer the same worker. Messaging a job is the way to hand off or ask about it. A job note wakes nobody.

### Coordinator feed

Project managers can set [`settings.coordinator.feed`](settings.md) to `on` for inbox notices with normal wakes, or `quiet` to deliver merge notices without wakes. A red watched branch wakes the coordinator in both modes. The default is `off`. FireController resolves the coordinator at publication and creates no backlog for a vacancy.

- A watched branch turning red produces one notice with the branch and failed checks. A changed failure set replaces it. A green head or removing the branch from the watched list withdraws it. The operators continue to receive [instance health alerts](instance-health.md#watched-branch-ci) under their own policy.
- A verified merge of a queued PR produces one notice when its actual merge base is in the project's explicit watched branch list. The feed skips first observations of already-terminal PRs and applies the coordinator's explicit PR mute. Existing review or operator delivery to the coordinator takes precedence for the same transition.
- The ordinary [job blocker](job-state.md#blocker-notices) and [coordinator address](#addressing) routes continue to deliver under their existing policy.

The [inbox wake digest](worker-wake.md#wake-rule) and [agent inbox summary](agent-client.md#agent-inbox-summary) group pending feed notices by branch, with an overflow count. The wake helper, its startup scan, inbox reminders and hosted MCP wakes exclude quiet feed notices. Ordinary inbox reads include them.

### Retirement

Retiring a worker does not move its roles. They show as `vacant_holder_retired`, and in the same transaction the coordinator gets one Controller notice listing them. When the retired worker was the coordinator itself, or no coordinator is set, the instance's operators get the notice instead.

### Missing contacts

The project's home page says so when it has no working coordinator, or when the instance has no [health operators](instance-health.md) (shown only to people who can see instance health). Each notice says what is not delivered and links to where to set it. After an hour a missing coordinator also opens a `contact_missing` health issue for the operators.

A vacant role and a retired holder count as missing. A paused holder, or one that cannot be woken, does not: its messages wait in its inbox, and a failed wake has its own alert. An empty `review-queue-owner` has a stand-in, so it raises nothing.

### Surfaces

- CLI: `fc roles list`, `fc roles people` ([who is on the project](job-questions.md#people-and-their-inboxes)), `fc roles set NAME WORKER_ID --expect-revision N`, `fc roles set NAME --vacate --expect-revision N` and `fc roles history NAME`.
- MCP: `project_roles_list`, `project_role_set` and `project_role_history`.
- Browser: a worker's details page lists the project's roles with their state and what each built-in one receives. `coordinator` and `review-queue-owner` are listed even before they are first set. A role whose holder retired says that nobody has it, on the retired worker's page too. The page moves a role to that worker, vacates one the worker holds, or assigns a new role by name. Like the API, a change needs project write, not management; a read-only sign-in sees the roles without the buttons.

Onboarding sets `coordinator` for a new project. Holding a role is routing, not authorization, with two exceptions: only the `coordinator` can [pass a PR whose CI cannot be read](github-merge-gate.md#when-ci-cannot-be-read), and only the `coordinator` or a project manager can [put an unreadable review record right](review-scheduling.md#when-a-saved-record-cannot-be-read). That keeps an ordinary worker from passing its own PR by mistake; it is not a security boundary, because any project writer can move the role.
