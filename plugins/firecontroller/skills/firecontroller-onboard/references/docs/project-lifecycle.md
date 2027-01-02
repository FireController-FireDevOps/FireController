# Project Lifecycle

This document owns how a project manager registers, shares, archives, restores and deletes a project without the instance administrator credential. It also covers restoring a retired worker and clearing a wake claim. The server, `fc`, MCP tools and the browser settings page implement it.

## Who can do what

A manager is a credential with a `manage` grant on a project. The instance administrator can do everything below as well.

| Action | Who | fc | MCP |
| --- | --- | --- | --- |
| Register a project | A personal credential (not a connector or browser session) that manages at least one active project | `projects create` | `project_create` |
| List projects | Any bearer credential; it sees the projects it holds a grant in, the administrator sees all | `projects list [--archived] [--cursor CURSOR]` | `project_list` |
| Archive, restore | Manager of that project | `projects archive`, `projects restore` | `project_archive`, `project_restore` |
| Follow a repository transfer or rename | Manager of that project | `projects repository-set --repository OWNER/REPO --key KEY` | `project_repository_set` |
| Delete | Manager of that project, confirming its handle | `projects delete --confirm HANDLE` | `project_delete` |
| List a project's credentials | Manager | `credentials list` | `project_credentials_list` |
| Label a credential | Manager, for a credential with access to that project | `credentials label` | `project_credential_label` |
| Add an existing credential | Manager, for their own credential or one in another project they manage | `credentials add` | `project_credential_add` |
| Change a credential's access (read, read and write, or manage) | Manager, for another credential with access to that project | `credentials update` | `project_credential_update` |
| Restore a retired worker | Project writer | `workers restore` | `worker_restore` |
| Clear a wake claim | Project writer | `workers wake-clear` | `worker_wake_location_clear` |

The browser settings page offers archive, restore and delete, the access list with label, change access, revoke and add, worker creation and worker restore to a manager's browser session. Registering a project stays an `fc` or MCP operation because a browser session is scoped to one project. A browser session reaches these routes only when it was opened with manage access; any other session gets 403, which the settings panels report as "cannot manage this project" without ending the session.

Project lists return up to 100 entries. To continue, pass the returned cursor as CLI `--cursor` or MCP `cursor` with the same archive filter.

## Registering a project

`POST /api/v1/projects` with `{name, repository, handle?, worker_name?, worker_type?, watched_branches?}` verifies the GitHub repository and creates the project. A non-administrator creator's credential receives `manage` on the new project in the same transaction, and the receipt names it as `manager_credential_id`. An optional `worker_name` paired with `worker_type` creates the first worker in the same transaction and returns `worker_id`. Optional `watched_branches` (usually `main` and `develop`) start the project's [watched branch CI](instance-health.md#watched-branch-ci) list. One repository belongs to one project; a manager who is not the administrator gets `repository_already_configured` without the other project's identity.

Setup calls in the new project use the same credential. `fc` and MCP address it with `--project PROJECT_ID` or `target_project`, which sends no acting worker there. This applies to `workers create`, `workers retire`, `workers restore`, `workers wake-clear`, `credentials grant|add|list|update|revoke`, and `projects archive|restore|delete`.

## Adding an existing login or connector

`POST /api/v1/projects/{project_id}/credentials/{credential_id}` with `{permissions, worker_ids?}` gives an existing credential access to the project and keeps its token. It works for personal logins, static connector tokens and OAuth app connectors. A connector needs `worker_ids` (one to sixteen active workers, or `["*"]` for all workers including later ones); a personal login takes none. The caller must manage the target project and either be that credential or manage another project where the credential already has access, so a manager can only extend credentials they can already see. A credential that already has access here returns `credential_already_granted`; change it with the permission or worker-list updates instead. A previously revoked grant row is reused while the credential is still active. Revoking a credential's last grant also revokes the credential, and adding it again returns `404 not_found`: create a new one instead.

`GET /api/v1/projects/{project_id}/credentials` lists active grants for a manager: ID, label, `kind` (`personal` or `connector`), permissions, connector worker IDs, OAuth app name, whether it is the caller, and the handles of the credential's other projects that the caller can also read. The list includes optional UTC timestamps `created_at` and `last_used_at` for the credential across all its projects. Creation is unknown for credentials issued before tracking began. Successful bearer, connector and browser session authentication queues a best-effort update, at most once per hour per credential. A busy queue, storage failure or shutdown may lose an observation. A missing date means unknown and an old date alone cannot establish that a login is safe to remove. Access shows relative dates with exact times on hover.

Labels are display metadata for managers; the list does not return credential secrets.

This is a bounded list of up to 32 credentials. Pass its top-level `cursor` as the next request's cursor; an absent cursor means the list is finished. A credential can show up to 32 shared project handles at once. If its item has `other_projects_cursor`, use the same GET with `credential_id` set to that item's ID and `cursor` set to that item's cursor. This returns only that credential, with the next shared handles and a new `other_projects_cursor` when more remain. Omission means the visible list is complete. The CLI accepts `--cursor` and `--credential-id`; MCP accepts `cursor` and `credential_id`. All pages recheck the current grants, so pages are not a frozen snapshot. A removed credential is unavailable rather than exposing its former shared projects.

A browser sign-in fixes its project list when it signs in, so it sees a newly added project after signing in again. A connector sees it on its next call through `connector_projects`.

## Changing access

`PUT /api/v1/projects/{project_id}/credentials/{credential_id}` with `{expected_permissions, permissions}` replaces a grant's permissions in this project and keeps its token, worker binding and other projects' grants. `manage` implies `read` and `write`, so the three levels are read, read and write, and manage. `expected_permissions` is the set the caller last saw; if the grant changed since, the server refuses with `409 credential_permissions_changed` and the current set. [Local API](local-api.md) owns the wire details.

Giving a read-only login write also asks who it acts as: one worker, or every worker. A login that also reaches other projects can only take every worker; for one worker, make the agent its own login. A login tied to one worker can no longer sign in to the website. Logins that already name their workers keep them.

When you open **Change access**, the Access panel keeps the permissions shown on that row as `expected_permissions` for this edit, even if the list refreshes. It refreshes the list after a change or a `credential_permissions_changed` refusal. If a save gets no answer, **Retry save** repeats the original change with the same key. Once the server confirms the grant changed, you can cancel and reopen **Change access** with the current permissions. Your own row has no such control, so a manager cannot lower their own access from the browser and lose these panels; use `fc credentials update` from another manager for that.

A project always keeps at least one personal login that can manage it. Revoking the last one, or changing it to read or write, is refused with `409 last_manager`, for the instance administrator too: give another personal login manage first. A connected app with manage does not count as the one that stays, because the app can end its own connection. Logins do not expire, and retiring a worker or changing a role does not touch anyone's manage access. Archiving and deleting a project are not affected.

## Labels

`PUT /api/v1/projects/{project_id}/credentials/{credential_id}/label` with `{label}` names a login or connector that has access to the project (1–80 UTF-8 bytes, without surrounding whitespace or control characters; an empty label clears it). The label is stored per credential in `credential_labels`, so every project's credential list and Access panel shows the same name. It is display text only and grants nothing.

## Repository transfer or rename

GitHub keeps a repository's ID across a transfer to another owner or a rename, and redirects the old name, but the controller compares full names on every provider read and fails closed while the stored name is stale. After moving the repository, the project's manager runs `projects repository-set --repository NEW_OWNER/NAME --key KEY` (`POST /api/v1/projects/{project_id}/repository` with `{"repository":"NEW_OWNER/NAME"}`). The server resolves the new name on GitHub and records it only when it is the same repository ID as the project's; a different repository is refused with `409 repository_identity_mismatch`. The receipt names the new and previous repository. Retain the exact request and key after an unknown outcome; exact replay returns the original receipt without another provider read. A fresh key with the name already recorded is `unchanged`. A stale concurrent verification that would replace a newer name fails with `409 repository_changed`; read the project and retry with a new key. This lifecycle operation may also follow a rename while a project is archived; ordinary project writes remain blocked. Review operations that were in flight across the move may fail closed and need a fresh request, so move a repository while its review queue is idle.

## Archive and restore

`POST /api/v1/projects/{project_id}/archive` and `/restore` with `{}` toggle a `project_archives` row. While archived:

- Ordinary writes to the project return `409 project_archived` regardless of credential. An authorized project manager can still call `/restore`. Reads keep working.
- Browser sign-in, switching and renewal check the login's role even for an archived project. This keeps the manager's restore action available and lets the same login open other projects. Each ordinary write still checks the archive.
- Project lists hide it unless `include_archived=true`; project reads show `archived_at`.
- A credential that manages only archived projects cannot register new projects.
- Archiving itself preserves the repository, data, grants and workers; restoring removes only the archive marker. Independent changes made while archived, such as an OAuth app disconnect or refresh-token revocation, are not undone. Revoked connector access must be re-established through the authorized connection setup.

Archiving does not stop provider work that is already running. Pause review execution first if that matters.

## Delete

`DELETE /api/v1/projects/{project_id}` with `{"confirm_handle": HANDLE}` and an idempotency key:

1. Writes a full database snapshot with SQLite `VACUUM INTO` to `<data dir>/project-deletions/<handle>-<UTC time>.sqlite` (owner-private, newest five kept).
2. Deletes, in one transaction, every row in any table with a `project_id` column, plus child rows without one that reference those rows, then the project. For a composite foreign key, every column must match the same parent row. Two projects can share a capture hash without sharing a release marker. Triggers on deletes are dropped and recreated with their exact SQL inside the same transaction: some forbid deletes, others would write records back for the project.
3. Revokes affected non-administrator credentials only if no remaining project grant gives them read, write or manage access. A retained grant on an archived project still keeps the credential; archiving restricts project writes without removing the grant.

The repository is free again afterwards. The receipt (`id`, `handle`, `rows_removed`, `snapshot`) is stored outside the deleted project, so an exact retry after success returns it. The deletion continues if the client stops waiting, and it may take minutes on a large database. The deleting transaction has one minute, and every other write waits for it. A project with several hundred thousand rows does not fit: after that minute the request fails with `overloaded` and nothing is deleted. Deleting the project that receives instance health alerts is refused with `project_is_operations_home` before rotating snapshots. The deleting transaction checks again in case the operations home changed.

Restoring from a deletion snapshot uses the ordinary [restore](backups.md) path with that file as the source database.

## Reviews

A new project has no review execution configuration. Usually the answer to ["How do you want to work?"](work-styles.md) sets it up. A manager can also turn reviews on directly with `reviews execution-configure --project PROJECT_ID --file CONFIG_JSON --key KEY` (MCP `review_execution_configure` with `target_project`), using `expected_revision` 0 and a `capability_id` the operator marked `manager_selectable` in the [review catalog](review-execution.md#operator-capabilities-and-project-configuration). Any other capability needs the instance administrator. Configuration never enrolls PRs or requests a review; automatic scheduling stays off until enabled separately.

## Workers and wake claims

`POST /api/v1/projects/{project_id}/workers/{worker_id}/restore` removes a worker's retirement if no active worker has its name (`worker_already_configured` otherwise). `DELETE /api/v1/projects/{project_id}/workers/{worker_id}/wake-location` removes the worker's [wake claim](worker-wake.md) so wakes stop until the next claim.

## Onboarding a project end to end

With a manager's own `fc` profile, create the project:

```sh
fc projects create --name NAME --repository OWNER/REPO --worker WORKER_NAME --worker-type permanent --watch-branch main --watch-branch develop --key KEY
```

Then choose one credential path:

- **Create a new connector credential** for this project:

  ```sh
  fc credentials grant --project PROJECT_ID --credential-file /private/agent/credentials/worker.token --connector-worker WORKER_ID --permission read --permission write --key KEY
  ```

- **Reuse an existing connector credential** from another project you manage. Find its ID in that project, then add it to the new project only if it does not already have access there:

  ```sh
  fc credentials list --project SOURCE_PROJECT_ID
  fc credentials add CREDENTIAL_ID --project PROJECT_ID --permission read --permission write --worker WORKER_ID --key KEY
  ```

Use the same credential file in the profile. In the linked example, the relative path resolves to the file passed to the grant command.

Then create the worker's private profile and launchers as in [onboarding](onboarding.md#private-agent-setup-commands), and let only its designated long-running chat claim wakes if its launcher has not already done so.
