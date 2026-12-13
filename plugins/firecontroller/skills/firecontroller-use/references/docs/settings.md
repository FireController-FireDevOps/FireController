# Operator settings

Typed operator settings control review admission, job quiet checks, launch receipt deadlines, and contact notifications. A descriptor names the key, value type and bounds, default, valid scopes, effect boundary and required authority. Current values include their effective source, whether an instance veto applies, and each scope's stored value and revision.

| Key | Values | Default | Effect |
| --- | --- | --- | --- |
| `settings.review.auto_restack` | `on`, `off` | `off` | `off` stops new automatic branch pushes. See [auto-restack](review-source.md#auto-restack). |
| `settings.review.hosted_dispatch` | `on`, `hold` | `on` | `hold` stops new Hosted allowance queries and review posts. Issued queries and reviews can still be observed, recovered and settled. |
| `settings.review.cli_dispatch` | `on`, `hold` | `on` | `hold` stops new CLI provider processes, including allowance checks. Running attempts settle normally. |
| `settings.jobs.quiet_timeout_seconds` | 1–2592000 seconds | 7200 | Default age for active work to become quiet. A per-job setting takes precedence. |
| `settings.workers.launch_deadline_seconds` | 1–2592000 seconds | 600 | Time from queuing a new launch to receipt. Existing deadlines stay fixed. |
| `settings.contact.feed` | `off`, `on`, `quiet` | `off` | Project-only [contact feed](project-roles.md#contact-feed). `on` wakes the contact. `quiet` delivers to the inbox. |

The review, job and worker settings accept instance and project overrides. The project value wins when present, followed by the instance value and the built-in default. An explicit instance `off` or `hold` vetoes a project `on` for its key. With neither override, existing defaults apply. Review dispatch checks holds when selecting and reserving attempts, in admission transactions, and at the provider boundary. An operation held before admission can remain queued for release. If the final check refuses an attempt after the admission journal was committed, that attempt records `review_dispatch_held` as a known stop before the provider action. GitHub observation, reply watchers and recovery can continue during either hold. The browser shows effective dispatch holds on Delivery and Reviews.

The existing [routine wake interval](worker-wake.md#routine-wake-interval) uses a project-only worker key handled by the same store and explicit key routes.

## Access and tools

Project read permission allows discovery, effective values and history. A project manager can set or reset a project override. Instance mutations require the instance administrator's bearer credential. Browser sessions retain project scope. The browser Settings page exposes both scopes to write-enabled sessions and project edits to managers. Project readers see hold notices on Delivery and Reviews.

| HTTP route within `/api/v1/projects/{project_id}` | Result |
| --- | --- |
| `GET /settings` | Registered shared setting descriptors. |
| `GET /settings/{key}` | The effective value, source, veto, descriptor and scope revisions. |
| `PUT /settings/{key}` | Body `{scope, value, expected_revision}` and an explicit `Idempotency-Key`. Supply a canonical string to set the scope or explicit JSON null to reset it. |
| `GET /settings/{key}/history` | Newest-first audit page for `scope`, with optional `limit` and `cursor`. Each row records revision, value or reset, actor and timestamp. Adjacent revisions give the previous value. |

A write returns `{key,scope,revision,outcome}` with `updated` or `unchanged`. Revision zero means the scope has no history. Reset restores inheritance and retains the resulting scope revision. A stale write returns `409 setting_revision_conflict` with `current_revision`. Retry uncertain writes with the original request, project, worker and key.

CLI commands are `fc settings list`, `get KEY`, `set KEY VALUE`, `reset KEY` and `history KEY`. For writes and history, pass `--project` to select the bound project scope. Writes require `--expect-revision N --key IDEMPOTENCY_KEY`. MCP provides `setting_list`, `setting_read`, `setting_set`, `setting_reset` and `setting_history`. MCP history and writes take an explicit scope.

## Storage and restore

Settings use the revisioned operator-variable table and a reserved internal namespace with a finite shared key set and a worker-bound routine key family. This keeps the existing 32 opaque variables per scope independent. Opaque variable reads, including `doctor`, omit settings. Writes to the public `settings.` namespace use the typed API. If a legacy opaque key matches a registered key, the typed read and write return `setting_key_collision` for the affected scope. Review controls fail closed until that collision is resolved.

Backup validation checks the typed namespace, scope and values as well as the same revision and attribution history used by opaque variables. The storage table and schema stay the same. The [operator configuration inventory](records/operator-config-inventory-2026-12-12.md) records the original source pass and proposed later work.
