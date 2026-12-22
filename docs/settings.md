# Operator settings

> Links labeled historical donor describe that source revision. They do not establish support or qualification for this checkout. Verify the current connected instance's tools before using those workflows.

**Availability in this checkout:** There is no generic typed-settings HTTP registry, `fc settings` command, MCP `setting_set`, or matching generic Settings-page control. Registry examples below are historical donor reference, including dispatch holds; do not use them to change this release. Use installed feature-specific controls where available: `review_policy_read` / `review_policy_configure` for review requirements and new-PR sizing, `review_execution_read` / `review_execution_configure` for authorized execution configuration, and the existing [Health settings](instance-health.md) for health configuration. These controls are not substitutes for an unshipped dispatch hold.

In the donor design, every operator setting lives in this one registry: review admission, review execution and policy, scheduling, watched branches, health routing, job quiet checks, launch receipt deadlines and contact notifications. There is no second write path for any of them. A descriptor names the key, value type and bounds, default, valid scopes, effect boundary and required authority. Current values include their effective source, whether an instance veto applies, and each scope's stored value and revision.

| Key | Values | Default | Scopes | Effect |
| --- | --- | --- | --- | --- |
| `settings.review.auto_restack` | `on`, `off` | `off` | instance, project | `off` stops new automatic branch pushes. See [auto-restack (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/review-source.md#auto-restack). |
| `settings.review.integration_branch` | a branch name, or empty | empty | project | While auto-restack is on, merges every queued PR head the named branch lacks into it. See [integration branch (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/review-source.md#integration-branch). |
| `settings.review.hosted_dispatch` | `on`, `hold` | `on` | instance, project | `hold` stops new Hosted allowance queries and review posts. Issued queries and reviews can still be observed, recovered and settled. |
| `settings.review.cli_dispatch` | `on`, `hold` | `on` | instance, project | `hold` stops new CLI provider processes, including allowance checks. Running attempts settle normally. |
| `settings.review.summary_posts` | `on`, `hold` | `on` | instance, project | `hold` keeps finished review summaries queued instead of posting them to GitHub. Releasing the hold posts them oldest first. |
| `settings.review.base_repair` | `on`, `hold` | `on` | instance, project | `hold` stops the automatic same-base PR repair; the PR stays held for its owner. |
| `settings.review.poll_open_seconds` | 10–86400 seconds | 60 | instance, project | Metadata poll interval for an open PR. With signed webhooks the poll is a fallback of at least 600 seconds. Only an explicit value replaces the default. |
| `settings.review.poll_ci_seconds` | 10–86400 seconds | 300 | instance, project | CI poll interval for an open PR. With signed webhooks at least 900 seconds. Only an explicit value replaces the default. |
| `settings.review.cli_prepare_seconds` | 30–3600 seconds | 120 | instance, project | Preparation budget of a CLI review. |
| `settings.review.hosted_prepare_seconds` | 30–3600 seconds | 300 | instance, project | Preparation budget of a Hosted review. |
| `settings.review.dispatch_seconds` | 60–14400 seconds | 1200 | instance, project | Dispatch phase budget of one review. |
| `settings.review.git_fetch_seconds` | 10–1800 seconds | 60 | instance, project | Budget of one review workspace Git fetch. |
| `settings.review.cli_slots` | 1–16 | 4 | instance | CLI reviews the instance runs at once across all logins. Per-login limits and allowance still apply. |
| `settings.retention.capture_days` | 1–3650 days | 30 | instance | Age at which finished review captures are released. |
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
| `settings.review.paused` | `off`, `on` | `off` | project | Pauses all review execution for the project; running work settles. Store `execution`. |
| `settings.review.mode` | `independent`, `stacked` | `independent` | project | Reviews PRs each on its own or one at a time in stack order. Store `execution`. |
| `settings.review.queue_sort` | `auto`, `manual` | `auto` | project | Orders the review queue automatically or keeps the saved order. Store `execution`. |
| `settings.review.channels` | `cli`, `hosted`, comma separated | `cli,hosted` | project | Review channels the project runs. Store `execution`. |
| `settings.review.automatic_hosted` | `on`, `off` | `off` | project | Starts Hosted reviews automatically; turning it on records the writer and their bound worker as the authorizer. Store `scheduling`. |
| `settings.review.automatic_cli` | `on`, `off` | `off` | project | Starts CLI reviews automatically, with the same authorizer. Store `scheduling`. |
| `settings.review.required_channels` | `cli`, `hosted`, comma separated | none | project | Channels a PR needs before it counts as reviewed. Set it first; the other policy settings build on it. Store `policy`. |
| `settings.review.max_files` | 0–100000 | 0 | project | Most changed files a PR may have for review; 0 means no limit. Store `policy`. |
| `settings.review.block_on_incoming_findings` | `on`, `off` | `off` | project | Holds new reviews of a PR while it has incoming findings to decide. Store `policy`. |
| `settings.review.round_defaults` | JSON | none | project | Fixed round limits for new PRs, `{"hosted":{"minimum":1,"maximum":2},"cli":{"minimum":1,"maximum":3}}`. Setting it clears the tiers. Store `policy`. |
| `settings.review.round_size_tiers` | JSON | built-in tiers | project | Three file-count tiers that set new PRs' rounds, in the shape `review_policy_read` shows. Setting it clears fixed limits. Store `policy`. |
| `settings.ci.watched_branches` | branch names, comma separated, at most ten | none | project | Branches whose CI failures raise a [health alert](instance-health.md#watched-branch-ci). Store `branches`. |
| `settings.health.operations_home` | project id | none | instance | Project that receives instance health issues. Changing it clears the operators. Store `health`. |
| `settings.health.operators` | worker ids, comma separated, at most 16 | none | instance | Active workers in the operations home project who receive health issues. Store `health`. |
| `settings.contact.feed` | `off`, `on`, `quiet` | `off` | project | Project-only [contact feed](project-roles.md#contact-feed). `on` wakes the contact. `quiet` delivers to the inbox. |

The design keys `settings.review.plan_rescan_seconds` and `settings.retention.decision_days` are not implemented in this checkout. See [automatic planning](review-scheduling.md#automatic-hosted-requests) and [decision history](review-scheduling.md#bounded-scheduler-decision-history) for the current cadence and retention rules.

Integer descriptors carry `minimum`, `maximum` and `unit`. Text descriptors (`type: text`) take at most 2048 bytes of printable UTF-8. Timing and threshold settings read an unreadable stored value as the built-in default and log it; holds treat an unreadable value as held.

Settings with both scopes accept instance and project overrides. The project value wins when present, followed by the instance value and the built-in default. An explicit instance `off` or `hold` vetoes a project `on` for its key. With neither override, existing defaults apply. Review dispatch checks holds when selecting and reserving attempts, in admission transactions, and at the provider boundary. An operation held before admission can remain queued for release. If the final check refuses an attempt after the admission journal was committed, that attempt records `review_dispatch_held` as a known stop before the provider action. GitHub observation, reply watchers and recovery can continue during either hold. The browser shows effective dispatch holds on Delivery and Reviews.

## Settings kept in their own record

The following describes the historical donor registry, not this checkout's feature-specific write paths.

Settings with a `store` in their descriptor keep their value in that feature's revisioned record rather than in the settings table: `execution` (review execution configuration), `scheduling`, `policy`, `branches` and `health`. They are read and written through the same routes, tools and page as every other setting. All keys of one store share its revision, so read the setting first and send the `project` (or `instance`) revision it reports. They have no inherited instance value, and `history` refuses them with `setting_history_unavailable`; the feature's own history and events keep the audit. Writes run in the setting's transaction, so a refused write changes nothing. Review execution must be set up with `review_execution_configure` (capability, queue) before its settings can be written, and `required_channels` must be set before the other policy settings.

Settings marked `write: project_write` need project write; other project settings need a project manager. Per-PR rounds, per-PR scheduling pauses, queue order and priority, worker pauses and wake locations, follow and mute, project roles, the review capability binding and the presentation's suggested PR size are records about one PR, worker or role, or a published document, so they keep their own tools. [Which settings can an operator change?](design/operations/settings.md) lists each one with its reason.

The existing [routine wake interval (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/worker-wake.md#routine-wake-interval) uses a project-only worker key handled by the same store and explicit key routes.

## Access and tools

**Historical donor design (not available in this checkout).** The generic routes, browser page and settings commands below are retained as design reference only. Operators must use the feature-specific controls listed under Availability above; those controls do not provide a generic registry or dispatch holds.

Project read permission allows discovery, effective values and history. A project manager can set or reset a project override; settings marked `project_write` need only project write. Instance mutations require the instance administrator's bearer credential. Browser sessions retain project scope. The browser Settings page groups the settings and shows a project value control with Save and Reset wherever the sign-in has the setting's project write authority (`project_write` or a project manager); no worker needs to be selected for those generic Settings writes. Automatic Hosted and Automatic CLI use the separate [scheduling controls](review-scheduling.md): browser Hosted enablement requires explicit selection of an authorizing worker in the queue, and CLI enablement uses CLI, MCP or the scheduling API with a retained authorizing worker. Elsewhere it says why the value cannot be changed there. Instance-only settings show their value and are changed by an instance administrator with `fc settings set`. Project readers see hold notices on Delivery and Reviews.

| HTTP route within `/api/v1/projects/{project_id}` | Result |
| --- | --- |
| `GET /settings` | Registered shared setting descriptors. |
| `GET /settings/{key}` | The effective value, source, veto, descriptor and scope revisions. |
| `PUT /settings/{key}` | Body `{scope, value, expected_revision}` and an explicit `Idempotency-Key`. Supply a canonical string to set the scope or explicit JSON null to reset it. |
| `GET /settings/{key}/history` | Newest-first audit page for `scope`, with optional `limit` and `cursor`. Each row records revision, value or reset, actor and timestamp. Adjacent revisions give the previous value. |

A write returns `{key,scope,revision,outcome}` with `updated` or `unchanged`. Revision zero means the scope has no history. Reset restores inheritance and retains the resulting scope revision. A stale write returns `409 setting_revision_conflict` with `current_revision`. Retry uncertain writes with the original request, project, worker and key.

In the donor design, CLI commands are `fc settings list`, `get KEY`, `set KEY VALUE`, `reset KEY` and `history KEY`. For writes and history, pass `--project` to select the bound project scope. Writes require `--expect-revision N --key IDEMPOTENCY_KEY`. MCP provides `setting_list`, `setting_read`, `setting_set`, `setting_reset` and `setting_history`. MCP history and writes take an explicit scope; `setting_read`, `setting_set` and `setting_reset` accept `target_project`.

## Storage and restore

The following describes historical donor storage and restore validation, not qualification of this checkout.

Settings use the revisioned operator-variable table and a reserved internal namespace with a finite shared key set and a worker-bound routine key family. This keeps the existing 32 opaque variables per scope independent. Opaque variable reads, including `doctor`, omit settings. Writes to the public `settings.` namespace use the typed API. If a legacy opaque key matches a registered key, the typed read and write return `setting_key_collision` for the affected scope. Review controls fail closed until that collision is resolved.

Backup validation checks the typed namespace, scope and values as well as the same revision and attribution history used by opaque variables. The storage table and schema stay the same. The [operator configuration inventory](records/operator-config-inventory-2026-12-12.md) records the original source pass and proposed later work.
