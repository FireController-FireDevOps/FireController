# Project Lifecycle

This document covers project registration, project access, archive and restore, and worker setup.

## Who can do what

A project manager holds the selected project's `manage` grant. That grant is not instance administration.

| Action | Authorization | Supported interface |
| --- | --- | --- |
| Register a project | Instance administrator or personal bearer managing an active project | `POST /api/v1/projects`, `fc projects create`, `project_create` |
| List projects | Native bearer sees granted projects, instance administrator sees all | `GET /api/v1/projects`, `fc projects list`, `project_list` |
| Read a selected project | Project read | `GET /api/v1/projects/{project_id}` |
| Create a worker separately | Project write | `POST /api/v1/projects/{project_id}/workers`, bound `fc workers create`, private project settings |
| Rename a worker | Project write | `POST /api/v1/projects/{project_id}/workers/{worker_id}/rename`, private worker details |
| Delete a project | Project manager or instance administrator | `fc projects delete --confirm HANDLE --key KEY`, `project_delete` or HTTP |
| Archive or restore a project | Project manager or instance administrator | The scoped archive and restore HTTP routes below |
| List or label access | Project manager or instance administrator | Scoped credential list and label HTTP routes |
| Add an existing credential to a project | Project manager or instance administrator | Scoped credential add HTTP route |
| Grant or change project access | Project manager or instance administrator | Scoped credential API, or bound `fc credentials grant` / `add` / `update` / `revoke` |
| Clear a wake claim | Connector explicitly bound to that worker | See [Codex wake delivery](worker-wake.md) |

## Registering a project

Use `POST /api/v1/projects` with `{name, repository, handle?, worker_name?, watched_branches?}`. The server verifies stable GitHub repository identity, then returns `{id, handle, revision, outcome}`. A personal manager receives a management grant on the new project and its `manager_credential_id`. Providing `worker_name` creates the first worker in the same transaction and returns `worker_id`. Optional watched branches start the project's [watched branch CI](instance-health.md#watched-branch-ci) list. Only one project can own the same repository within an instance. If `repository_already_configured` is returned, verify the existing project and request access rather than creating a duplicate.

To create a worker separately, use `POST /api/v1/projects/{project_id}/workers` with `{name}`, or `fc workers create --name WORKER_NAME --key KEY` from a profile already bound to that project with write access. The [setup API contract](local-api.md#project-and-worker-setup) describes the remaining request guards. Keep the exact request and idempotency key on uncertain outcomes. The private project settings page can create the worker record without launching an agent or granting a credential. Rename an active worker with `{expected_name,name}` and an explicit key; it never changes the worker ID or existing assignments. The private worker management panel shows the exact current name and permits a guarded rename. Project deletion and changing credential authority remain outside these browser controls.

## Adding an existing login or connector

Use `fc credentials add CREDENTIAL_ID --permission read --key KEY` in the target project. For a connector, repeat `--worker WORKER_ID` for each allowed worker or use `--worker '*'` for all.

`POST /api/v1/projects/{project_id}/credentials/{credential_id}` with `{permissions, worker_ids?}` gives an existing credential access to the project and keeps its token. It works for personal logins, static connector tokens and OAuth app connectors. A connector needs `worker_ids` (one to sixteen active workers, or `["*"]` for all workers including later ones). For a personal login with read and write, confirm all workers with `worker_ids: ["*"]` or `--worker '*'`. The login stays personal. Omit workers for read-only and manager logins. The caller must manage the target project and either be that credential or manage another project where the credential is already active. Instance administrators may also use this route. A credential that already has access here returns `credential_already_granted`; change it with the permission or worker-list updates instead. A previously revoked grant row is reused only while its credential remains active. Revoking the last active grant also revokes the credential; adding that credential again returns `404 not_found`, including for an instance administrator. Register a new credential instead.

`GET /api/v1/projects/{project_id}/credentials` lists active grants for a manager: ID, label, `kind` (`personal` or `connector`), permissions, connector worker IDs, OAuth app name, whether it is the caller, and the handles of the credential's other projects that the caller can also read. Labels are display metadata for managers; the list does not return credential secrets.

The optional `created_at` and `last_used_at` fields show when the credential was issued and when the server last recorded its use. The server samples use at most once an hour and may skip observations under load.

Each page contains up to 32 credentials. Use the top-level `cursor` alone to get the next page. Each credential can show up to 32 shared projects. To continue one row, send its `other_projects_cursor` as `cursor` and its ID as `credential_id`. Only that credential is returned. For either list, a missing cursor means the list is complete. Each request checks access again. A cursor belongs to the same caller, project and list.

Use `fc credentials list --cursor CURSOR` for the next grants. Include `--credential-id ID` for more projects on one row. The MCP tool `project_credentials_list` uses the same two fields as the HTTP request.

When browser project switching is enabled, sign-in captures a bounded project list, and a newly granted project is not guaranteed to appear even after signing in again. Connect directly to the authorized target by its project handle or ID if it is absent from discovery. A connector sees its newly granted project on its next call through `connector_projects`.

## Changing access

`PUT /api/v1/projects/{project_id}/credentials/{credential_id}` with `{expected_permissions, permissions, connector_worker_id?, any_worker?}` replaces a grant's permissions in this project and keeps its token, existing worker binding and other projects' grants. When giving an unbound reader read and write access, name its worker with `connector_worker_id` or choose `any_worker: true`. A login shared across projects must stay unbound. `manage` implies `read` and `write`, so the three levels are read, read and write, and manage. `expected_permissions` is the set the caller last saw; if the grant changed since, the server refuses with `409 credential_permissions_changed` and the current set. [Local API](local-api.md) owns the wire details.

Before demoting or revoking a personal login that manages the project, give another personal login the `manage` grant. A connected app can end its own connection, so it cannot serve as the remaining manager. Removing the last manager returns `409 last_manager`, even for the instance administrator.

Use the documented HTTP route or `fc credentials update` from an authorized management profile.

## Labels

`PUT /api/v1/projects/{project_id}/credentials/{credential_id}/label` with `{label}` names a login or connector that has access to the project (1–80 UTF-8 bytes, without surrounding whitespace or control characters; an empty label clears it). The label is stored per credential in `credential_labels`, so each project's credential list shows the same name. It is display text only and grants nothing.

## Repository transfer or rename

A rename or transfer may leave the recorded repository name stale. A manager of that bound project can run `projects repository-set --repository NEW_OWNER/NAME --key KEY` or call MCP `project_repository_set` with `repository` and `idempotency_key` (HTTP `POST /api/v1/projects/{project_id}/repository` with `{"repository":"NEW_OWNER/NAME"}`). The server verifies the new name with GitHub and changes it only when the repository ID is unchanged. A different repository is refused with `409 repository_identity_mismatch`. The receipt records the new and previous repository names; a fresh key for the same name returns `unchanged`. Retain the exact request and key after an unknown outcome. Archived projects must be restored before changes. In-flight reviews may fail closed across a rename; move a repository while its queue is idle. This neither requests a review nor changes project binding.

## Archive and restore

`POST /api/v1/projects/{project_id}/archive` and `/restore` with `{}` archive or restore the project. While archived:

- Ordinary writes to the project that pass the authorization checks return `409 project_archived`, including writes by instance administrators. Authentication or permission failures can instead return `401` or `403` before the archive check. An authorized project manager can still call `/restore`. Authorized reads keep working.
- Project lists hide it unless `include_archived=true`; project reads show `archived_at`.
- Archiving itself preserves the repository, data, grants and workers; restoring removes only the archive marker. Independent changes made while archived, such as an OAuth app disconnect or refresh-token revocation, are not undone. Revoked connector access must be re-established through the authorized connection setup.

Archiving does not stop provider work that is already running. Pause review execution first if that matters.

## Delete

`DELETE /api/v1/projects/{project_id}` with `{"confirm_handle": HANDLE}` and an idempotency key works as follows.

1. Writes a full database snapshot to `<data dir>/project-deletions/<handle>-<UTC time>.sqlite` (owner-private, newest five kept).
2. Deletes, in one transaction, every row in any table with a `project_id` column, plus child rows without one that reference those rows, then the project. For a composite foreign key, every column must match the same parent row. Two projects can share a capture hash without sharing a release marker. Triggers on deletes are dropped and recreated with their exact SQL inside the same transaction: some forbid deletes, others would write records back for the project.
3. Revokes affected non-administrator credentials only if no remaining project grant gives them read, write or manage access. A retained grant on an archived project still keeps the credential; archiving restricts project writes without removing the grant.

The repository is free again afterwards. The receipt (`id`, `handle`, `rows_removed`, `snapshot`) is stored outside the deleted project, so an exact retry after success returns it. The deletion continues if the client stops waiting, and it may take minutes on a large database. The deleting transaction has one minute, and every other write waits for it. A project with several hundred thousand rows does not fit: after that minute the request fails with `overloaded` and nothing is deleted. Deleting the project that receives instance health alerts is refused with `project_is_operations_home` before rotating snapshots. The deleting transaction checks again in case the operations home changed.

Restoring from a deletion snapshot uses the ordinary [restore](backups.md) path with that file as the source database.


## Reviews

A new project has no review execution configuration. Ask the instance administrator to bind the capability supported by this release and verify the readback before initiating a review.

## Workers and wake claims

See [Worker retirement](worker-retirement.md). Clearing a claim invalidates future wake checks but does not recall an accepted wake or stop a helper that already passed its final check. For a coordinated handoff, [stop the old helpers and wait for their queue children](worker-wake.md#moving-a-binding-without-a-late-wake-from-the-old-helper).

## Onboarding a project end to end

Have the administrator register the project, then create the first worker separately as above. If no target-project management profile exists, the instance administrator registers the SHA-256 of the token bytes from a separate private credential after trimming surrounding whitespace (not the raw file bytes), matching `credentials grant`, through the [scoped setup API](../skills/firecontroller-onboard/SKILL.md#new-installation-or-project), explicitly with `permissions: ["manage"]` and no connector worker binding. Project registration alone grants no credential, and a read/write credential cannot grant access. Bind the new credential to a private management profile for the verified instance, target project and worker. Use an explicitly private profile file distinct from the ordinary worker's file; the following examples assume `/private/agent` is a real private directory and the manager credential file is already protected. `profile create` does not append to an existing configuration. Do not put the instance administrator credential into either profile. Create and verify the management binding separately:

```sh
fc --profiles-file /private/agent/manager-profiles.json --profile TARGET_PROJECT_MANAGER profile create --server https://controller.example.com --instance INSTANCE_ID --project PROJECT_ID --worker WORKER_ID --credential-file credentials/manager.token
fc --profiles-file /private/agent/manager-profiles.json --profile TARGET_PROJECT_MANAGER doctor
```

Once verified and bound to the **target project**, use it for ordinary project-client grants:

```sh
fc --profiles-file /private/agent/manager-profiles.json --profile TARGET_PROJECT_MANAGER credentials grant --credential-file /private/agent/credentials/worker.token --permission read --permission write --connector-worker WORKER_ID --key KEY
```

This command grants access to the project selected by the profile. For read and write, use `--connector-worker WORKER_ID` to bind a connector to one active worker. Choose `--any-worker` instead only for a personal login that should act as every worker. The [connector credential API](local-api.md#connector-credential-mutations) describes the worker binding. Keep instance administrator credentials out of ordinary worker profiles. Create the worker's private profile and launchers as in [onboarding](onboarding.md#private-agent-setup-commands).
