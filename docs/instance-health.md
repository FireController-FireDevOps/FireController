# Instance health

The controller records instance faults and sends notices to the operators of one operations home project. It can also send critical alerts to a private ntfy topic. External monitoring of `/readyz` covers a controller that cannot send its own alerts.

## Checks

After starting HTTP serving, the daemon begins an asynchronous inbox notice pass. The first detector check begins after 30 seconds, then checks repeat every five minutes. Startup records the restart issue before serving but does not wait for inbox delivery. Each detector check commits issue state before independently attempting inbox and phone notifications. Due non-branch alerts are attempted before remote branch polling, and branch alerts after it. The daemon records a boot after opening the guarded database and before daemon schema and managed backup setup. A clean shutdown marks the boot after the daemon workers have joined. A failed startup keeps the last recorded phase. Previous-instance boots do not count after a restore.

| Issue | Opens | Clears |
| --- | --- | --- |
| Local or offsite backup | Failed, overdue, or unknown for more than an hour. Critical after 24 hours open. | Backup health recovers. A running retry preserves the existing issue. |
| Unclean restart | The previous start ended without a clean shutdown. Three unclean starts in one hour are critical. | 24 hours without a new unclean start. |
| Stuck review operation | An operation stays preparing, posting, active or uncertain for two hours with no operation update or attempt transition in that window. Each scan examines at most 50 matching operations. | The operation leaves the checked states or shows recent activity. |
| Low disk space | On supported Unix builds, the data filesystem has less than 15% free. Less than 5% is critical. | Free space reaches 15%. |
| High memory use | In the daemon's own Linux cgroup v2, usage less reclaimable file cache exceeds 85% of a finite local limit for three checks. | Usage falls to 85% or less. |
| Worker wake or controller fault | A project writer reports `wake_failed`, `wake_stuck` or `controller_fault`. A report is critical after 24 hours open. | The reporter clears the issue or an operator resolves it. |

Native Windows does not sample free disk space. An unavailable sample neither opens nor clears a disk issue; no disk alert on an unsupported build does not establish that the volume is healthy. Monitor free disk space separately on Windows.

The built-in memory check reads only the daemon's own cgroup, not its ancestors. A local `memory.max=max` means no limit is set at that level, not that the daemon is free from an ancestor limit. A missing, unlimited or unavailable local sample resets the consecutive-check streak but does not clear an existing issue. When the effective limit is set above the daemon's cgroup, or that hierarchy is not visible to the daemon, monitor it externally. Compare usage and limit from the same limiting cgroup.

Offsite checks track each configured report file separately across label changes, duplicate labels and unreadable reports. Readable reports supply a display label in the issue detail.

A local backup becomes overdue after its interval, its attempt timeout, 40 minutes of shared phase lease allowance and five minutes of reporter grace.

An open issue is unique by kind and subject. Ordinary checks update its last observation on a change or at most once an hour. Resolved issues are retained for 90 days. The `instance_health` domain is included in [backups](backups.md).

## Operators

The instance administrator selects an operations home project and up to 16 distinct active workers in that project. Instance administrators using a bearer client can read and resolve from any accessible project. A browser session needs a current, explicit management grant for the connected operations home project; its backing credential's instance-admin authority does not apply. An operator uses a connector credential bound to their worker. Operators and project managers can access health in the operations home project with the corresponding project read or write grant. Resolution and settings receipts require current health access on replay.

The **Health** tab appears in the operations home project for callers with access. It defaults to open issues, keeps the All issues and Resolved filters in the URL, and links to issue details with copyable handoff text. Users with browser write access can resolve an issue by selecting a worker and entering a note.

Operators are eligible for one Inbox notice on open and up to three reminders, at least 24 hours apart. A scheduled check can run two Inbox passes, one for non-branch issues and another for watched-branch issues. Each pass checks up to 50 due issues against the current roster of up to 16 operators in one transaction. An isolated publication error rolls back only that issue's notices and delivery markers, so successful siblings can commit if the pass transaction itself succeeds. Cancellation or transaction failure can roll back the whole pass. Detector state and ntfy delivery are separate. Later passes retry with the same notice keys while issues remain open; an issue that resolves before a pass succeeds may have no opening notice. Explicit worker reports are unchanged. Older notices stay pending until acknowledged. Resolution updates the issue without sending another inbox message. On each wake, operators review their inbox and the open issue list, then acknowledge the notices they have handled. Replacing the operator roster does not reset notices or reminders already recorded for an issue. Incoming operators should review the open Health list at handoff even if their Inbox is empty.

When configured, critical issues push at urgent priority on open and at most daily thereafter once delivery is recorded. An issue with a recorded critical push is eligible for a clear notification when it resolves. A failed delivery remains eligible for retry on later checks; an unrecorded clear notification is no longer retried once the issue has been resolved for more than seven days. If ntfy accepts a critical or clear notification but the controller cannot record that delivery, a later check may send it again. The daemon accepts these optional flags:

- `--health-push-url-file` reads one HTTPS ntfy topic URL from an owner-private regular file. The topic URL is secret and is never returned or logged. On Windows, before enabling this option, the administrator must verify that the file and its containing path are private to the daemon account, including inherited permissions. fcd does not verify Windows ACLs. If you cannot verify privacy, leave the option unset.
- `--backup-offsite-health-file` reads one redacted offsite status file. Repeat it for up to eight mirrors. Before enabling a mirror on Windows, verify effective ACLs on both the file and its parent directory, including inherited permissions. Only the authorized backup reporter and trusted administrators should be able to write or replace the file; the daemon needs read access. fcd checks that the input is a regular file and validates the report, but it does not verify Windows ACLs or authenticate the writer. On Unix it also rejects group or other access bits on the file. If you cannot verify the Windows writer boundary, leave the option unset.

The host deployment helper selects instance-health file flags differently from the low-level Kubernetes helper: when a rollout actually runs and `--instance-health-mode` is omitted, it enables them if both staged host files exist (`operator-hosted-v1/health-push.url` and `operator-health/restore-proof.json`) or the current Controller has health push configured. Enable refuses if either staged file is missing. A successful explicit disable removes both deployment flags for that rollout, but a later plain deployment that runs a rollout will re-enable them if both files remain staged. A plain deployment of the already-live release can skip rollout (or run postflight only), so it does not apply this selection rule. To apply enabling to the already-live release, use `--instance-health-mode enable`. To keep them disabled, take the staged push URL file out of deployment staging while preserving its owner-private custody and deploy with `--instance-health-mode disable`. This is the host helper's selection rule, not evidence that the target daemon implements both flags: use a compatible image, and the preflight refuses an unsupported option before changing admission.

## API and clients

A temporary refresh failure leaves the last phone alerts visible with a warning. If access ends or the service identity changes, the panel hides the list and passes the error to the browser session.

The Workers list hides a computer when its last Claude reading or expected reset expires and it has no Codex reading. It checks each minute, even without a new response.

The project health API below `/api/v1/projects/{project_id}/health` exposes `issues`, `issues/{issue_id}`, `issues/{issue_id}/resolve`, `settings` and `test-push`. The issue list returns `visible: false` with an empty list to an authenticated project reader without health access. The list defaults to `state=open`. A bounded `state=all` request includes both states but returns resolved issues first, newest observation first within each state; it can omit open issues when resolved history fills the limit. Use `state=open` for current open issues. A test push is an external delivery limited to one attempt per minute per daemon process and is an exception to the [ordinary mutation retry guidance](local-api.md). Restarting the daemon resets the cooldown. If the outcome is unclear, check the notification topic before retrying. The same key can send another notification, even within a minute if the daemon restarted.

Project writers can report a worker fault with `PUT /api/v1/projects/{project_id}/workers/{worker_id}/health-issues/{kind}` and an idempotency key. The body takes `state` (`open` or `resolved`) and optional short `detail`. A `controller_fault` may include a FireController ID as `reference` to track separate faults. URLs and opaque token-like text, including bare digests, are redacted before report storage and notification. Use the structured reference to identify the issue. Manual resolution notes use the same redaction before storage and in the response; they are not included in the clear push. Each project can have up to 20 open controller faults and open up to 20 episodes in a rolling 24-hour window. Updates and resolutions remain available at the limit. Within a notification pass, due daemon-detected warnings take priority over due worker reports. The daemon still processes the local (non-branch) pass before remote branch polling; this is not a global ordering across passes.

The bound health-report client supports current worker IDs. Some retained IDs are not supported by that client and need a separate compatibility decision.

Report identity is separate from its shortened display label and is bound to the exact project, worker, report kind and reference. Historically, the Health v7 migration retained an earlier report and its replay receipts only when retained evidence proved its owner. It closed unproved open reports and refused replay of unproved receipts without submitting the report again. This intermediate revision no longer runs that migration: startup refuses an installed Health v6 domain instead of backfilling it. Use matching recovery tooling as described in [hosting](hosting.md#databases-from-older-versions).

Use `fc health --help` to see the supported argument syntax. Run these commands from the intended bound profile:

```text
fc health list [--all] [--limit N]
fc health read ISSUE_ID
fc health resolve ISSUE_ID --note TEXT --key KEY
fc health settings
fc health settings-set --home PROJECT_ID [--operator WORKER_ID]... --key KEY
fc health test-push --key KEY
fc health report KIND --state open|resolved [--detail TEXT] [--reference ID] [--worker WORKER_ID] --key KEY
```

The browser’s optional Stuck Work view groups an open detector with a controller-fault report only when the current operation or attempt and its retained typed report identity match. An unavailable or unrelated report remains an independent Health issue. The original issue details and resolved history remain available in Health; the open list avoids duplicate cards while a report is shown in Stuck Work; the grouping does not change delivery, severity, or resolution. The list endpoint returns this bounded, read-only projection when called with `stuck_work=true` under the existing operations-home access rule.

The Go client filters the first 50 stalled reviews across the instance to the selected project. If the response reaches that limit, the client sets `may_be_incomplete` even when no rows match the project. An empty list then cannot rule out a stalled review.

The list defaults to open issues and a limit of 50 (range 1–100). `settings-set` replaces the full operator roster; omit `--operator` to set an empty roster. Use up to 16 distinct active workers. For reports, `KIND` is `wake_failed`, `wake_stuck` or `controller_fault`; only `controller_fault` takes `--reference`. If `--worker` is omitted, the client uses its bound worker. See the test-push retry exception above.

The bound MCP server exposes `health_issues_list`, `health_issue_read`, `health_issue_resolve`, `health_settings_read`, `health_settings_replace`, `health_test_push` and `health_issue_report`.

## Watched-branch CI

The monitor observes the exact head of each configured watched branch through its project's current review read capability. It attributes Actions check runs only to push suites naming that branch and commit; check runs from PR validation or a workflow callback sharing the commit are excluded unless attributed to a matching push suite. Project commit statuses are still read at the exact commit, and a failing status shared with a PR can make the watched branch red. Unavailable, pending, and moved-head observations do not clear an open warning.

A new or changed failure set generates one Controller-origin Inbox message for the current active project contact, unless that worker already receives the operator notice in the same project. The Inbox message records what was observed; current state and recovery remain in instance health. No contact means no contact message. A contact lookup or publication failure rolls back only that branch's contact state and is reported separately. The observed health issue remains available to operators and phone delivery; other watches still progress. Later checks retry the contact handoff if the branch is still red. A recovered branch is not re-alerted solely to replay an undelivered contact notice. If stored failure history would exceed 4,000 failures or its 4 MiB encoded state budget, the monitor retains the previous set and can send one contact notice on entering overflow, with an explicit history-full message. Incomplete evidence does not clear the warning; a complete, green observation can still clear it. This observation does not change branch protection, required CI decisions, or review scheduling.

Before rolling back to a build without watched-branch CI, if the current daemon is still available, verify CI independently and close only confirmed stale watched-branch issues through the authorized Health interface. Treat this as best effort: an observation already in flight can create a successor before shutdown.

After stopping the newer daemon, and before starting a rollback build against the retained database, check the issue list again if the deployment has a supported maintenance path that can read and resolve issues without starting either monitor. This post-stop check can catch successors created during shutdown. The Health list has a maximum of 100 open issues and no pagination; a full response is not a complete inventory. Read known issue IDs individually through the supported Health interface where available. Repeat the open list after resolving confirmed stale entries to reveal any formerly hidden entries, but do not resolve valid warnings just to get a smaller list. A full list with no way to account for omitted issues leaves cleanup incomplete. If that path is unavailable, there is no guaranteed race-free cleanup: after cutover, verify CI independently and resolve only confirmed stale issues as soon as the Health interface is available. The older monitor may deliver a retained opening before that check, does not reconcile this issue kind, and does not honor the newer same-project contact-opening receipt. Stale or duplicate Inbox openings and configured critical phone pushes can occur. Closing an issue cannot retract delivery that already happened. Treat rollback-era branch notifications as unverified until independently checked.

## Remaining delivery

Host-side restore and heartbeat automation, inbox notice supersession, owned work conditions and controller fault triage are later slices. The current monitor reads existing facts and reports faults. It has no host scheduler or provider execution role.
