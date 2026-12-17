# Operator settings

Typed operator settings control review admission, job quiet checks, launch receipt deadlines, and contact notifications. A descriptor names the key, value type and bounds, default, valid scopes, effect boundary and required authority. Current values include their effective source, whether an instance veto applies, and each scope's stored value and revision.

| Key | Values | Default | Scopes | Effect |
| --- | --- | --- | --- | --- |
| `settings.review.auto_restack` | `on`, `off` | `off` | instance, project | `off` stops new automatic branch pushes. See [auto-restack](review-source.md#auto-restack). |
| `settings.review.hosted_dispatch` | `on`, `hold` | `on` | instance, project | `hold` stops new Hosted allowance queries and review posts. Issued queries and reviews can still be observed, recovered and settled. |
| `settings.review.cli_dispatch` | `on`, `hold` | `on` | instance, project | `hold` stops new CLI provider processes, including allowance checks. Running attempts settle normally. |
| `settings.review.summary_posts` | `on`, `hold` | `on` | instance, project | `hold` keeps finished review summaries queued instead of posting them to GitHub. Releasing the hold posts them oldest first. |
| `settings.review.base_repair` | `on`, `hold` | `on` | instance, project | `hold` stops the automatic same-base PR repair; the PR stays held for its owner. |
| `settings.review.poll_open_seconds` | 10–86400 seconds | 60 | instance, project | Metadata poll interval for an open PR. With signed webhooks the poll is a fallback of at least 600 seconds. Only an explicit value replaces the default. |
| `settings.review.poll_ci_seconds` | 10–86400 seconds | 300 | instance, project | CI poll interval for an open PR. With signed webhooks at least 900 seconds. Only an explicit value replaces the default. |
| `settings.review.plan_rescan_seconds` | 1–300 seconds | 15 | instance | Idle spacing of automatic review planning passes. |
| `settings.review.cli_prepare_seconds` | 30–3600 seconds | 120 | instance, project | Preparation budget of a CLI review. |
| `settings.review.hosted_prepare_seconds` | 30–3600 seconds | 300 | instance, project | Preparation budget of a Hosted review. |
| `settings.review.dispatch_seconds` | 60–14400 seconds | 1200 | instance, project | Dispatch phase budget of one review. |
| `settings.review.git_fetch_seconds` | 10–1800 seconds | 60 | instance, project | Budget of one review workspace Git fetch. |
| `settings.review.cli_slots` | 1–16 | 4 | instance | CLI reviews the instance runs at once across all logins. Per-login limits and allowance still apply. |
| `settings.retention.capture_days` | 1–3650 days | 30 | instance | Age at which finished review captures are released. |
| `settings.retention.decision_days` | 1–3650 days | 7 | instance | Age of kept selection decisions; the newest 256 per project and channel are always kept. |
| `settings.health.disk_warn_percent` | 1–50 percent | 15 | instance | Free data-volume share below which health warns. |
| `settings.health.disk_critical_percent` | 1–50 percent | 5 | instance | Free data-volume share below which health is critical. |
| `settings.health.memory_warn_percent` | 50–99 percent | 85 | instance | Memory share of the limit that warns after three checks. |
| `settings.health.stuck_work_seconds` | 600–604800 seconds | 7200 | instance | Age of queued review work with no progress that is reported as stuck. |
| `settings.health.hosted_stuck_seconds` | 600–604800 seconds | 3600 | instance | Age of a running Hosted review with no progress that is reported as stuck. |
| `settings.health.restore_proof_max_age_days` | 1–60 days | 8 | instance | Age at which a missing restore proof raises a health issue. |
| `settings.inbox.reminder_first_seconds` | 300–604800 seconds | 3600 | instance, project | First reminder for an owned condition or pending inbox. The wake helper receives the project's cadence with each digest. |
| `settings.inbox.reminder_second_seconds` | 300–604800 seconds | 14400 | instance, project | Spacing of later reminders. |
| `settings.jobs.quiet_timeout_seconds` | 1–2592000 seconds | 7200 | instance, project | Default age for active work to become quiet. A per-job setting takes precedence. |
| `settings.workers.launch_deadline_seconds` | 1–2592000 seconds | 600 | instance, project | Time from queuing a new launch to receipt. Existing deadlines stay fixed. |
| `settings.contact.feed` | `off`, `on`, `quiet` | `off` | project | Project-only [contact feed](project-roles.md#contact-feed). `on` wakes the contact. `quiet` delivers to the inbox. |

Integer descriptors carry `minimum`, `maximum` and `unit`. Timing and threshold settings read an unreadable stored value as the built-in default and log it; holds treat an unreadable value as held.

Settings with both scopes accept instance and project overrides. The project value wins when present, followed by the instance value and the built-in default. An explicit instance `off` or `hold` vetoes a project `on` for its key. With neither override, existing defaults apply. Review dispatch checks holds when selecting and reserving attempts, in admission transactions, and at the provider boundary. An operation held before admission can remain queued for release. If the final check refuses an attempt after the admission journal was committed, that attempt records `review_dispatch_held` as a known stop before the provider action. GitHub observation, reply watchers and recovery can continue during either hold. The browser shows effective dispatch holds on Delivery and Reviews.

The existing [routine wake interval](worker-wake.md#routine-wake-interval) uses a project-only worker key handled by the same store and explicit key routes.

## Access and tools

Project read permission allows discovery, effective values and history. A project manager can set or reset a project override. Instance mutations require the instance administrator's bearer credential. Browser sessions retain project scope. The browser Settings page groups the settings and lets managers edit project values; instance-only settings show their value and are changed by an instance administrator with `fc settings set`. Project readers see hold notices on Delivery and Reviews.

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
