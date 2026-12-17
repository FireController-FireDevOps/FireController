# Which settings can an operator change?

Checked against `origin/develop` at `6d9ba6c80` (18 Dec 2026) and the live instance's `setting_list`. It starts from the [12 Dec inventory](../../records/operator-config-inventory-2026-12-12.md) and the [13 Dec verdicts](../../records/operator-config-verdicts-2026-12-13.md). **NEW** marks a setting that is missing from both.

## Invariants

- **TESTED** An instance `off` or `hold` beats a project `on` for the same key. [TestAutoRestackSettingScopesValidationAndReplay](../../../internal/opvars/settings_test.go), [TestDispatchSettingsCatalogResetAndHistory](../../../internal/opvars/settings_test.go)
- **TESTED** A dispatch hold stops new review work at selection, reservation and admission, while running work settles. [TestDispatchHoldBlocksSelectionReservationAndAdmission](../../../internal/reviewexec/attempts_test.go)
- **TESTED** Typed settings never use up the 32 opaque variables of a scope. [TestSnapshotSeparatesTypedSettingsFromOpaqueCapacity](../../../internal/opvars/snapshot_test.go)
- **UNTESTED** Each live control has exactly one write path. A plain value goes in the [settings registry](../../../internal/settingsmodel/model.go). A control that running review work pins by revision, that carries a worker's authorization, or that belongs to one PR, worker or role keeps its own revisioned store, for example [project review policy](../../../internal/reviewexec/policy.go).

## How many there are

| Where it lives | Count | How to change it |
| --- | --- | --- |
| [Settings registry](#settings-registry) | 27 | Settings page, `fc settings`, MCP `setting_*`. Live. |
| [Other live controls](#other-live-controls) | 12 | Each has its own page, CLI command and MCP tool. Live. Kept out of the registry; see why below. |
| [Startup and host](#startup-and-host) | 18 | `fcd` flags, private config files, `deploy.py` options, host units. Restart or redeploy. |
| [Fixed in code](#fixed-in-code) | 25 | Not changeable. The 8 rows proposed for exposure became registry rows R8 to R27; F33 was removed. |
| **Total** | **82** | 8 proposed rows split into 20 registry keys. 10 marked NEW. |

"Proposal" is the verdict from 13 Dec (rank in brackets) unless the row is NEW. "Expose live" means a live setting, which per the invariant above belongs in the registry.

## Settings registry

| # | Setting | Default | Proposal | Why |
| --- | --- | --- | --- | --- |
| R1 | `settings.review.auto_restack` | `off` | Keep live (1) | Stop unexpected branch pushes without stopping coordination. Now wired: the code-level pause was removed. |
| R2 | `settings.review.hosted_dispatch` | `on` | Keep live (2) | Stop new CodeRabbit quota spend while issued work settles. |
| R3 | `settings.review.cli_dispatch` | `on` | Keep live (3) | Drain a broken CLI reviewer without killing running attempts. |
| R4 | `settings.jobs.quiet_timeout_seconds` **NEW** | 7200 | Keep live | Projects differ in how long work can sit before it counts as quiet. A per-job value still wins. |
| R5 | `settings.workers.launch_deadline_seconds` **NEW** | 600 | Keep live | Slow hosts need longer for a spawned worker to send its startup receipt. |
| R6 | `settings.contact.feed` (project only) **NEW** | `off` | Keep live | Lets a project choose whether its contact is woken, only inboxed or not told about red watched branches and merges. |
| R7 | `settings.wake.routine_interval_seconds.<worker>` | 900 | Keep live (20) | The routine wake interval is the main usage cost of an idle worker. |
| R8 | `settings.review.summary_posts` (was F2) | `on` | Built 18 Dec | Hold summary posts during a comment flood or embargo; held summaries stay queued and post when released. |
| R9 | `settings.review.base_repair` (was F4) | `on` | Built 18 Dec | Stop unexpected same-base GitHub writes without stopping reads; the PR stays held for its owner. |
| R10 | `settings.review.poll_open_seconds` (was F1) | 60 | Built 18 Dec | Lower GitHub API load on a busy project. With webhooks it never polls more often than every 600 s. |
| R11 | `settings.review.poll_ci_seconds` (was F1) | 300 | Built 18 Dec | Same for CI polls; floor 900 s with webhooks. |
| R12 | `settings.review.plan_rescan_seconds` (was F1, instance) | 15 | Built 18 Dec | Planning passes dominate idle CPU; a quiet instance can plan less often. |
| R13 | `settings.review.cli_prepare_seconds` (was F6) | 120 | Built 18 Dec | Large repos on slow links need longer CLI preparation. |
| R14 | `settings.review.hosted_prepare_seconds` (was F6) | 300 | Built 18 Dec | Same for Hosted preparation. |
| R15 | `settings.review.dispatch_seconds` (was F6) | 1200 | Built 18 Dec | A slow provider or large PR can need a longer dispatch phase. |
| R16 | `settings.review.git_fetch_seconds` (was F6) | 60 | Built 18 Dec | A large repo's first fetch can take longer than a minute. |
| R17 | `settings.review.cli_slots` (was F7, instance) | 4 | Built 18 Dec | A small host may need 2; four fit the 1536 MiB container. Gates starts live. |
| R18 | `settings.retention.capture_days` (was F5, instance) | 30 | Built 18 Dec | A slow audit can need longer custody of review captures. |
| R19 | `settings.retention.decision_days` (was F5, instance) | 7 | Built 18 Dec | Same for selection decisions; the newest 256 per lane are always kept. |
| R20 | `settings.health.disk_warn_percent` (was F3, instance) | 15 | Built 18 Dec | Large disks need an earlier warning in percent terms. |
| R21 | `settings.health.disk_critical_percent` (was F3, instance) | 5 | Built 18 Dec | Same for the critical level. |
| R22 | `settings.health.memory_warn_percent` (was F3, instance) | 85 | Built 18 Dec | A host with tight memory needs an earlier warning. |
| R23 | `settings.health.stuck_work_seconds` (was F3, instance) | 7200 | Built 18 Dec | Large queues need earlier stuck-work alerts. |
| R24 | `settings.health.hosted_stuck_seconds` (was F3, instance) | 3600 | Built 18 Dec | Same for a running Hosted review. |
| R25 | `settings.health.restore_proof_max_age_days` (was F3, instance) | 8 | Built 18 Dec | Restore freshness depends on the site's proof calendar. |
| R26 | `settings.inbox.reminder_first_seconds` (was F8) | 3600 | Built 18 Dec | Overnight projects want slower reminders; the wake helper gets the cadence with each digest. |
| R27 | `settings.inbox.reminder_second_seconds` (was F8) | 14400 | Built 18 Dec | Same for later reminders. |

## Other live controls

These are live but each has its own store. They stay out of the registry on purpose (decided 18 Dec):

- L1 to L5 and L7 are written as one revisioned record that running review operations pin (`configuration_revision`, `policy_revision`, `scheduling_revision`). Splitting them into separate keys would let a running review see half of a change.
- L2 also records which worker and credential authorized automatic requests. A plain setting has no authorizer, so moving it would remove that check.
- L6, L10, L11 and L12 belong to one PR, worker or role, not to a project or instance.
- L8 and L9 are lists picked at setup. They change rarely and already have one write path each.

| # | Setting | Where today | Proposal | Why |
| --- | --- | --- | --- | --- |
| L1 | Review execution setup and project pause | `review_execution_configure`, Reviews page | Expose live (3) | Picks capability, mode and queue; the pause stops a whole project's reviews. |
| L2 | Automatic Hosted and CLI requests, per-PR pause | `review_scheduling_configure`, queue row | Expose live (6) | Turn a channel on after checking quota, or pause one PR during a release. |
| L3 | Queue priority, sort, required channels, incoming-finding policy | `review_policy_configure`, queue | Expose live (22) | Push a release fix forward or require the channels a project wants. |
| L4 | Project round defaults (fixed min/max per lane) | `review_policy_configure` | Expose live (23) | Review budgets differ per project. |
| L5 | Round size tiers **NEW** | `review_policy_configure` `round_size_tiers` | Expose live | Three file-count tiers set new PRs' CLI and Hosted rounds (built-in 1–10, 11–40, 41–100 files). Small PRs should not get large-PR budgets. |
| L6 | Per-PR lane rounds, taper and extra-round grants | `review_rounds_configure`, PR row | Expose live (23) | A risky PR needs more rounds than its project default. |
| L7 | Review file ceiling and suggested PR size | `review_policy_configure`, presentation | Expose live (14) | Generated trees and small hand-reviewed repos need different limits. |
| L8 | Watched branches | `project_watched_branches_set` | Expose live | Picked per project at setup, never derived. |
| L9 | Operations home project and instance operators | `health_settings_replace` | Expose live | Says who receives instance health issues. Instance administrator only. |
| L10 | Worker pause and wake location | `worker_pause_replace`, `worker_wake_location_claim` | Expose live (10) | Stop one worker's wakes. A host- or project-wide wake stop is still missing. |
| L11 | Notice follow and mute | `review_following_update` | Expose live (21) | Quiet a noisy PR without losing urgent alerts. |
| L12 | Project roles (contact, review-queue owner) | `project_role_set` | Expose live | Routes project messages and review notices to one holder. |

## Startup and host

| # | Setting | Where today | Proposal | Why |
| --- | --- | --- | --- | --- |
| S1 | Provider catalog: executables, logins, Hosted identity, CLI allowance timeout (60 s) | `--review-catalog` private JSON | Keep startup (5, 26) | Each site has its own executables and host-local credentials. |
| S2 | CLI reviews per account (2, range 1–16) | `--review-cli-parallel` | Add a live lower limit (15) | Lower admission near a shared login's quota without a restart. |
| S3 | Managed backups: destination, interval, keep, byte budget, timeout, lease | `--backup-*` | Add a live pause (4) | Pause new attempts under disk or lease pressure; keep storage binding at startup. |
| S4 | Store history retention: interval, horizons, dry run | `--retention-*`, `deploy.py --retention-mode` | Add a live pause (9) | Pause pruning during disk pressure; horizons stay at startup. |
| S5 | Merge gate App, projects, branches, checks | `--merge-gate-config` | Keep startup (11) | Binds a site's own GitHub App. |
| S6 | GitHub token, webhook secret, observation batching | `--github-*`, `--lifecycle-*` | Keep startup (24) | Use signed webhooks where ingress allows, polling elsewhere. |
| S7 | Interfaces: listen address, remote MCP origins, history collection | `--listen`, `--remote-mcp-*`, `--history-collection`, `deploy.py --remote-mcp-mode` | Keep startup (25) | Private sites can leave network MCP off. |
| S8 | Queue-sort write gate | `--queue-sorting-writes` | Keep startup (22) | Guards writes until rollback readers are qualified. |
| S9 | Health push destination and health file | `--health-*`, `deploy.py --instance-health-mode` | Add a live quiet switch (7) | Quiet an alert storm while durable issues and inbox notices continue. |
| S10 | Schema migration timeout | `--schema-migration-timeout` | Keep startup | Large databases need longer migrations. |
| S11 | Offsite transfer: schedule, keep, timeout, mirrors | Host unit and private config | Keep startup (16) | Slow or metered links need their own window. |
| S12 | Weekly restore proof calendar | systemd timer, default Sunday 04:30 Pacific/Auckland | Keep startup, drop the Auckland default (17) | The calendar is a site choice. |
| S13 | Host heartbeat (5 min, 150 s deadline) | Host unit, private URL file | Keep startup (18) | Sites with outside monitoring choose their own checks. |
| S14 | Deployment resources: host, paths, memory 1536 MiB, drain 600 s, snapshots 2 | `deploy.py` flags, private `deploy.json` | Keep startup (19) | RAM and rollback budgets differ per host. |
| S15 | Managed CodeRabbit CLI image, legacy mount removal **NEW** | `deploy.py --managed-coderabbit-cli`, `--detach-coderabbit-mount` | Keep startup | Puts the CLI inside the private image instead of a host bind. |
| S16 | Controller `/tmp` size **NEW** | `deploy.py --tmp-size-limit` | Keep startup | Review workspaces need scratch space sized to the host disk. |
| S17 | Deploy only when idle **NEW** | `deploy.py --require-idle` | Keep startup | Avoids cancelling a running backup during a deploy. |
| S18 | Wake helper: skip list, quiet hours, settle/stuck timings, host list cap | Host wake config | Keep startup (20) | Host-local routing. Reconnect and delivery retries stay fixed. |

## Fixed in code

| # | Setting | Today | Proposal | Why |
| --- | --- | --- | --- | --- |
| F9 | Restack cadence and quiet period | 3 m pass, 15 m retry, 1 h conflict | Leave | R1 covers urgent stops. |
| F10 | Startup GitHub review repairs | Once per start | Leave | A per-restart toggle invites drift. |
| F11 | Hosted first allowance query | 3 m window, 62 s minimum | Leave | Attribution needs a consistent window; R2 handles quota trouble. |
| F12 | Hosted missing-reply follow-up | 2/5/10/20/30 m, cap 3 | Leave | Tested retry policy limits duplicate posts. |
| F13 | Hosted recovery and completion windows | Poll 15 s, superseded 40 m | Leave | Belongs to the CodeRabbit adapter. |
| F14 | CLI recovery, draft and quota timing | Recovery 15 s, quota retry 1–5 m | Leave | R3 and S2 handle load. |
| F15 | Source and preparation retries | 30 s; 1–30 m | Leave | Finite retries settle. |
| F16 | Source worker pools | 2/4/4, lookahead 4 | Leave | Pool changes can starve cheap reads. |
| F17 | Transport and provider budgets | 32/256 pending, CI wait 900 s | Leave | Diagnose before raising. |
| F18 | Capture and evidence sizes | CLI 16 MiB, Hosted 48 MiB | Leave | Records, transports and backups must match. |
| F19 | Worker supervision backoff | 5 s–2 m | Leave | A crashing worker needs diagnosis. |
| F20 | Workspace and Git cache upkeep | Repack hourly, prune 2 d | Leave | Tied to lock safety. |
| F21 | SQLite and HTTP resources | 8 readers, 2 s transactions | Leave | Needs profiling first. |
| F22 | Quiet wait ceilings | MCP 180 s, CLI 900 s | Leave | Cursors avoid lost replies. |
| F23 | HTTP sizes and paging | 256 KiB in, 16 MiB out, page 100 | Leave | Stable wire budget. |
| F24 | MCP envelopes and batches | 2 MiB, batch 25 | Leave | Qualify against long waits first. |
| F25 | Browser refresh | Queue 5 m, presence 15 s | Leave | Low-rate fallback reads. |
| F26 | Browser stream bounds | SSE 1 MiB, 45 s idle | Leave | Server, browser and proxy must agree. |
| F27 | Repository identity and links | FireController-FireDevOps/FireController | Leave | Shared by all installations. |
| F28 | Contributor PR size guidance | 60–80 files | Leave | This repo's guidance; S-rows and L7 cover other repos. |
| F29 | GitHub cache and schedule persistence **NEW** | Save every 15 m and on shutdown; schedule reused within 30 m | Leave | Lets a deploy revalidate with free 304s. No site needs a different value. |
| F30 | Actions log reads **NEW** | Last 2 MiB first, 32 KiB pages, one read at a time | Leave | Keeps answers under the MCP reply budget. |
| F31 | CLI rolling-window recheck **NEW** | Uses the provider's proven deadline | Leave | Provider-owned timing, not a site choice. |
| F32 | GitHub auto-merge | GitHub owns it | Leave | Repo owners manage it in GitHub. |
| F33 | `firemud-dot` wake skip sample | wake README | Removed 18 Dec | Ben-specific example in a generic product; now a neutral profile name. |
