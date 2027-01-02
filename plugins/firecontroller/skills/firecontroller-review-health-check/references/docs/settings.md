# Operator settings

Every operator setting lives in this one registry: review admission, review execution and policy, scheduling, watched branches, health routing, job quiet checks, launch receipt deadlines and coordinator notifications. There is no second write path for any of them: [ways of working](work-styles.md) saves several at once through this one. A descriptor names the key, value type and bounds, default, valid scopes, effect boundary and required authority. Current values include their effective source, whether an instance veto applies, and each scope's stored value and revision.

| Key | Values | Default | Scopes | Effect |
| --- | --- | --- | --- | --- |
| `settings.review.auto_restack` | `on`, `off` | `off` | instance, project | `off` stops new automatic branch pushes. See [auto-restack](review-source.md#auto-restack). |
| `settings.review.integration_branch` | a branch name, or empty | empty | project | While auto-restack is on, merges every queued PR head the named branch lacks into it. See [integration branch](review-source.md#integration-branch). |
| `settings.review.integration_report_workflow` | a workflow file name, or empty | empty | project | Starts that workflow on the integration branch, input `pull`, for each queued PR head it first checks. See [integration branch](review-source.md#integration-branch). |
| `settings.review.full_ci_workflow` | a workflow file name, or empty | empty | project | With the label and status settings, reruns the workflow that reported pending once reviews close. Put `base-<sha>` in the run name or link the pending status to its run and include `merge <sha>` in its description. Use full commit IDs. See [full CI on review close](review-source.md#full-ci-on-review-close). |
| `settings.review.full_ci_label` | a label, or empty | empty | project | The label FireController adds before that rerun and removes once the status reports. See [full CI on review close](review-source.md#full-ci-on-review-close). |
| `settings.review.full_ci_status` | a commit status context, or empty | empty | project | The status the project's CI sets pending after quick checks only. See [full CI on review close](review-source.md#full-ci-on-review-close). |
| `settings.review.full_ci_more` | a JSON list of `{"workflow","label","status"}` in at most 240 bytes, or empty | empty | project | Further full-CI sets, each handled like the first. See [full CI on review close](review-source.md#full-ci-on-review-close). |
| `settings.review.full_ci_stack_depth` | 0–100 PRs | 0 | project | Full CI on review close starts only for the first this many PRs of each stack; deeper PRs wait for their place. 0 means every depth. See [full CI on review close](review-source.md#full-ci-on-review-close). |
| `settings.review.hosted_dispatch` | `on`, `hold` | `on` | instance, project | `hold` stops new Hosted allowance queries and review posts. Issued queries and reviews can still be observed, recovered and settled. |
| `settings.review.cli_dispatch` | `on`, `hold` | `on` | instance, project | `hold` stops new CLI provider processes, including allowance checks. Running attempts settle normally. |
| `settings.review.summary_posts` | `on`, `hold` | `on` | instance, project | `hold` keeps finished review summaries queued instead of posting them to GitHub. Releasing the hold posts them oldest first. |
| `settings.review.base_repair` | `on`, `hold` | `on` | instance, project | `hold` stops the automatic same-base PR repair; the PR stays held for its owner. |
| `settings.review.poll_open_seconds` | 10–86400 seconds | 60 | instance, project | Metadata poll interval for an open PR. With signed webhooks the poll is a fallback of at least 600 seconds. Only an explicit value replaces the default. |
| `settings.review.poll_ci_seconds` | 10–86400 seconds | 300 | instance, project | CI poll interval for an open PR. With signed webhooks at least 900 seconds. Only an explicit value replaces the default. |
| `settings.review.plan_rescan_seconds` | 1–300 seconds | 15 | instance | Idle spacing of automatic review planning passes. |
| `settings.review.cli_prepare_seconds` | 30–3600 seconds | 120 | instance, project | Preparation budget of a CLI review. |
| `settings.review.hosted_prepare_seconds` | 30–3600 seconds | 300 | instance, project | Preparation budget of a Hosted review. |
| `settings.review.dispatch_seconds` | 60–14400 seconds | 2400 | instance, project | How long one review may run once it is dispatched. A CLI review still running then is stopped as `cli_time_limit`. Dispatching a Hosted review, which only posts the request, gets at most 1200 seconds. |
| `settings.review.git_fetch_seconds` | 10–1800 seconds | 60 | instance, project | Budget of one review workspace Git fetch. |
| `settings.review.cli_slots` | 1–16 | 4 | instance | CLI reviews the instance runs at once across all logins. Per-login limits and allowance still apply. |
| `settings.retention.capture_days` | 30–3650 days | 30 | instance | Age at which finished review captures are released. Backups refuse captures released sooner. |
| `settings.retention.decision_days` | 1–3650 days | 7 | instance | Maximum last-seen age of selection decisions on reads and during write pruning. Writes also cap each project and channel at 256 records; old rows are not kept to meet that cap. |
| `settings.health.disk_warn_percent` | 1–50 percent | 25 | instance | Free data-volume share below which health warns. |
| `settings.health.disk_critical_percent` | 1–50 percent | 15 | instance | Free data-volume share below which health is critical. |
| `settings.health.memory_warn_percent` | 50–99 percent | 85 | instance | Memory share of the limit that warns after three checks. |
| `settings.health.stuck_work_seconds` | 600–604800 seconds | 7200 | instance | Age of queued review work with no progress that is reported as stuck. |
| `settings.health.hosted_stuck_seconds` | 600–604800 seconds | 3600 | instance | Age of a running Hosted review with no progress that is reported as stuck. |
| `settings.health.restore_proof_max_age_days` | 1–60 days | 8 | instance | Age at which a missing restore proof raises a health issue. |
| `settings.pages.pictures` | `off`, `on` | `off` | instance | Lets agents take [pictures of FireController's own pages](page-pictures.md) they can already read. Mainly for working on those pages; needs the page picture service. |
| `settings.inbox.reminder_first_seconds` | 300–604800 seconds | 3600 | instance, project | First reminder for an owned condition or pending inbox. The wake helper receives the project's cadence with each digest. |
| `settings.inbox.reminder_second_seconds` | 300–604800 seconds | 14400 | instance, project | Spacing of later reminders. |
| `settings.inbox.friction_review_days` | 0–90 days | 7 | instance, project | Days between [mistakes log](notes.md#mistakes-log) review reminders to the coordinator. 0 turns them off. |
| `settings.inbox.project_review_days` | 0–90 days | 14 | instance, project | Days the handwritten [top of the Project page](project-map.md#top-of-the-project-page) can go without an update before the coordinator gets a reminder. 0 turns it off. |
| `settings.jobs.quiet_timeout_seconds` | 1–2592000 seconds | 14400 | instance, project | Default age for active work to become quiet. A per-job setting takes precedence. |
| `settings.workers.retirement_idle_seconds` | 1–31536000 seconds | 86400 | project | Idle period without an open job before an eligible [temporary worker](worker-retirement.md#temporary-and-permanent-workers) retires. |
| `settings.workers.launch_deadline_seconds` | 1–2592000 seconds | 600 | instance, project | Time from queuing a new launch to receipt. Existing deadlines stay fixed. |
| `settings.workers.computer_steps` | `report`, `act` | `report` | project | What happens when a [computer that runs agents](computer-health.md) gets short of memory. `report` only tells the coordinator. `act` also holds back new workers there and asks working chats to slow down or finish. Switching to `report` releases the launch hold on the next launch poll; health actions still update on computer readings. Neither stops anything. |
| `settings.review.paused` | `off`, `on` | `off` | project | Pauses all review execution for the project; running work settles. Store `execution`. |
| `settings.review.mode` | `independent`, `stacked` | `independent` | project | Reviews PRs each on its own or one at a time in stack order. Store `execution`. |
| `settings.review.queue_sort` | `auto`, `manual` | `auto` | project | Orders the review queue automatically or keeps the saved order. Store `execution`. |
| `settings.review.channels` | `cli`, `hosted`, comma separated | `cli,hosted` | project | Review channels the project runs. Store `execution`. |
| `settings.review.automatic_hosted` | `on`, `off` | `off` | project | Starts Hosted reviews automatically; turning it on records the writer and their bound worker as the authorizer. Store `scheduling`. |
| `settings.review.automatic_cli` | `on`, `off` | `off` | project | Starts CLI reviews automatically, with the same authorizer. Store `scheduling`. |
| `settings.review.auto_enroll_authors` | JSON list of up to 16 author rules | empty | project | Queues open PRs by these GitHub accounts with the given rounds ([queueing PRs by author](review-execution.md#queueing-prs-by-author)); saving rules records the writer and their bound worker as the authorizer, so a browser sign-in without a worker is refused. Store `review_auto_enroll`. |
| `settings.review.required_channels` | `cli`, `hosted`, comma separated | none | project | Channels a PR needs before it counts as reviewed. Set it first; the other policy settings build on it. Store `policy`. |
| `settings.review.max_files` | 0–100000 | 0 | project | Most changed files a PR may have for review; 0 means no limit. Store `policy`. |
| `settings.review.block_on_incoming_findings` | `on`, `off` | `off` | project | Holds new reviews of a PR while it has incoming findings to decide. Store `policy`. |
| `settings.review.round_defaults` | JSON | none | project | Fixed round limits for new PRs, `{"hosted":{"minimum":1,"maximum":2},"cli":{"minimum":1,"maximum":3}}`. Setting it clears the tiers. Store `policy`. |
| `settings.review.round_size_tiers` | JSON | built-in tiers | project | Three file-count tiers that set new PRs' rounds, in the shape `review_policy_read` shows. Setting it clears fixed limits. Store `policy`. |
| `settings.ci.watched_branches` | branch names, comma separated, at most ten | none | project | Branches whose CI failures raise a [health alert](instance-health.md#watched-branch-ci). Store `branches`. |
| `settings.health.operations_home` | project id | none | instance | Project that receives instance health issues. Changing it clears the operators. Store `health`. |
| `settings.health.operators` | worker ids, comma separated, at most 16 | none | instance | Active workers in the operations home project who receive health issues. Store `health`. |
| `settings.coordinator.feed` | `off`, `on`, `quiet` | `off` | project | Project-only [coordinator feed](project-roles.md#coordinator-feed). `on` wakes the coordinator. `quiet` delivers merges to the inbox without a wake; a red branch still wakes. |

Integer descriptors carry `minimum`, `maximum` and `unit`. Text descriptors (`type: text`) take printable UTF-8, at most 2048 bytes in a setting with its own store and 240 in any other. Timing and threshold settings read an unreadable stored value as the built-in default and log it; holds treat an unreadable value as held.

Settings with both scopes accept instance and project overrides. The project value wins when present, followed by the instance value and the built-in default. An explicit instance `off` or `hold` vetoes a project `on` for its key. With neither override, existing defaults apply. Review dispatch checks holds when selecting and reserving attempts, in admission transactions, and at the provider boundary. An operation held before admission can remain queued for release. If the final check refuses an attempt after the admission journal was committed, nothing was sent, so the same request [returns to its queue](review-execution.md#interrupted-reviews) and waits for the hold to end. GitHub observation, reply watchers and recovery can continue during either hold. The browser shows effective dispatch holds on Delivery and Reviews.

## Settings kept in their own record

Settings with a `store` in their descriptor keep their value in that feature's revisioned record rather than in the settings table: `execution` (review execution configuration), `scheduling`, `policy`, `branches` and `health`. They are read and written through the same routes, tools and page as every other setting. All keys of one store share its revision, so read the setting first and send the `project` (or `instance`) revision it reports. They have no inherited instance value, and `history` refuses them with `setting_history_unavailable`; the feature's own history and events keep the audit. Writes run in the setting's transaction, so a refused write changes nothing. Review execution must be set up with `review_execution_configure` (capability, queue) before its settings can be written, and `required_channels` must be set before the other policy settings.

Settings marked `write: project_write` need project write; other project settings need a project manager. Per-PR rounds, per-PR scheduling pauses, queue order and priority, worker pauses and wake locations, follow and mute, project roles, the review capability binding and the presentation's suggested PR size are records about one PR, worker or role, or a published document, so they keep their own tools. [Which settings can an operator change?](design/operations/settings.md) lists each one with its reason.

The existing [routine wake interval](worker-wake.md#routine-wake-interval) uses a project-only worker key handled by the same store and explicit key routes.

## Access and tools

When validating additional full CI workflows, the Go settings model compares labels without regard to case and does the same for status names. It preserves the spelling of distinct names. This validation does not enable a workflow or register a settings control.

Project read permission allows discovery, effective values and history. A project manager can set or reset a project override; settings marked `project_write` need only project write. These cover everyday review tuning that is easily put back: how deep in a stack full CI runs, how often PRs and their CI are polled, and the time limits on review preparation, dispatch and Git fetches, beside the review execution, scheduling and policy settings. Dispatch holds, summary posts, base repair, automatic pushes and the choice of CI workflow, label and status stay with a project manager. Site-wide (instance) settings can be changed by a manager of the [operations home project](instance-health.md) acting in that project, or by the instance administrator from any project. Only the instance administrator can change `settings.health.operations_home` itself, because it decides whose managers have this right; until it is set, nobody else does. Either way this needs a bearer credential. Browser sessions retain project scope. The browser Settings page shows one section at a time from a menu with two parts, Way of working and Project. On a phone the menu is a box to pick from. A long section is split into titled cards. Each setting shows its name, what it does, its value (grey for the built-in default) and Change, with a "Changed here" tag when this project has its own value. Times read as minutes or hours. Change opens the full description, a value for this project (in the setting's own unit), Save, a button that goes back to the default or instance value, and History, wherever the sign-in has the setting's project write authority (`project_write` or a project manager); no worker needs to be selected for those generic Settings writes. Automatic scheduling uses the separate [scheduling controls](review-scheduling.md): browser Hosted enablement requires explicit selection of an authorizing worker in the queue; CLI enablement uses CLI, MCP or the scheduling API with a retained authorizing worker. Elsewhere the line offers View and says why the value cannot be changed there. Instance-only settings show their value and are changed by an instance administrator with `fc settings set`. Project readers see hold notices on Delivery and Reviews.

| HTTP route within `/api/v1/projects/{project_id}` | Result |
| --- | --- |
| `GET /settings` | Registered shared setting descriptors. |
| `GET /settings/{key}` | The effective value, source, veto, descriptor and scope revisions. |
| `PUT /settings/{key}` | Body `{scope, value, expected_revision}` and an explicit `Idempotency-Key`. Supply a canonical string to set the scope or explicit JSON null to reset it. |
| `GET /settings/{key}/history` | Newest-first audit page for `scope`, with optional `limit` and `cursor`. Each row records revision, value or reset, actor and timestamp. Adjacent revisions give the previous value. |

A write returns `{key,scope,revision,outcome}` with `updated` or `unchanged`. Revision zero means the scope has no history. Reset restores inheritance and retains the resulting scope revision. A stale write returns `409 setting_revision_conflict` with `current_revision`. Retry uncertain writes with the original request, project, worker and key.

The browser keeps the project revision from the first edit of a setting. Even if the page receives a newer value while you edit, saving or resetting that draft still checks the original revision. After a conflict, **Reload current value** discards the draft so you can edit the latest value.

CLI commands are `fc settings list`, `get KEY`, `set KEY VALUE`, `reset KEY` and `history KEY`. For writes and history, pass `--project` to select the bound project scope. Writes require `--expect-revision N --key IDEMPOTENCY_KEY`. MCP provides `setting_list`, `setting_read`, `setting_set`, `setting_reset` and `setting_history`. MCP history and writes take an explicit scope; `setting_read`, `setting_set` and `setting_reset` accept `target_project`.

## Storage and restore

Settings live in one append-only table, `operator_variable_history`, under a reserved internal namespace with a finite shared key set and a worker-bound routine key family.

The table is named after operator variables: free-form strings an administrator could set for agents to read. They were removed on 24 December 2026 because no project had set one, so agents and the website now show the same settings. Rows they wrote stay in the table and in backups, and nothing reads them. If one matches a registered setting's key, the typed read and write return `setting_key_collision` for the affected scope, and review controls fail closed until an operator resolves it.

Backup validation checks the typed namespace, scope and values as well as the revision and attribution history. The storage table and schema stay the same. The [operator configuration inventory](records/operator-config-inventory-2026-12-12.md) records the original source pass and proposed later work.
