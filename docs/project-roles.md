# Project roles

A role names a responsibility in one project and points at an active worker. Role
names are lowercase slugs, at most 63 characters; a project has at most 64
retained role names, including vacant roles. After 64 names have been created,
creating another returns `role_limit`; vacating a role does not free its name.
Reuse an existing role name.
This checkout retains the existing v1 role storage and the built-in `contact`
role used by notice routing. Assigning `review-queue-owner` selects its active
holder ahead of PR followers under the [review notice routing contract](review-notifications.md#one-owner-per-notice).
New nonempty assignments to `contact` and `review-queue-owner` must also
fit the Controller message replay identity contract: at most 128 UTF-8 bytes,
no whitespace, control characters or route-delimiter characters
(`/`, backslash, `%`, `?`, `#`), and not `.` or `..`. An incompatible
retained holder remains visible and can be explicitly vacated or reassigned
with its current revision; notices do not silently redirect to another worker.
Roles never grant access or review authority.

## API and clients

- `GET /api/v1/projects/{project_id}/roles`: project read access, returns the
  project ID and its current items (role, worker ID, state, revision and update time).
  A retired holder is reported as `vacant_holder_retired`.
- `PUT /api/v1/projects/{project_id}/roles/{role}`: project write access and
  an explicit Idempotency-Key; supply `{expected_revision,worker_id}`. New roles
  start at revision 0, empty worker ID vacates a role, conflict returns current revision.
- `GET /api/v1/projects/{project_id}/roles/{role}/history`: read access, one
  bounded newest-first page with a role and project-bound opaque cursor.

Use bound `fc roles list`, `fc roles set NAME WORKER_ID --expect-revision N --key KEY`
(or `fc roles set NAME --vacate --expect-revision N --key KEY`), and
`fc roles history NAME [--limit N] [--cursor CURSOR]`. MCP exposes
`project_roles_list`, `project_role_set` and `project_role_history`.
For retained holder IDs that look like options, use `fc roles set NAME --holder=WORKER_ID --expect-revision N --key KEY`
(or the separate `--holder WORKER_ID` value form). For example, `--holder=--vacate`
assigns the exact worker named `--vacate`; bare `--vacate` still clears the role.
Supply exactly one holder form or vacancy.
The private worker management panel permits role moves and vacancies under the
same revision and write authorization, and shows history.

## Addressing

The [durable messages API](local-api.md#durable-messages) also accepts
`role:NAME` and `job:JOB_ID` as recipient addresses; an indirect send resolves
the exact active worker within the authorized mutation and its receipt names
that worker. A vacant or retired role, an unassigned or absent job, or an
ambiguous retained worker identity refuses the send. Replaying an original key
does not resolve the address again. Direct worker receipts are unchanged.
A reply reference retains the parent and conversation; it does not retain the
parent's counterpart as its recipient. A fresh reply addressed to a role or job
deliberately selects the current holder or assignee, even if that changed since
the parent message. For a reply to the same counterpart, use its exact,
unambiguous retained worker ID.
Attaching a note to a job does not send a message or wake a worker.
