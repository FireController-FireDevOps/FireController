# Codex worker wake delivery

The enrollment tools bind a worker to an **existing Codex chat** on its own host.
Run the claim from the chat's own FireController worker binding, using the chat's
actual thread ID and the hostname visible to the Codex process. Reading, replacing
or clearing a location requires a connector credential explicitly bound to that
worker in the project. Selecting a worker for request attribution on an ordinary
project credential does not grant enrollment authority. The native project-manager
profile used by the host helper is separate from enrollment.

Enrollment records a proposal, not a delivery authorization. An instance
administrator must independently verify the worker's intended existing chat on
the named host, then approve its exact current revision, claim generation, host, and target through
the native `PUT /api/v1/projects/{project_id}/wake/approvals/{worker_id}` route.
Use the usual idempotency key and JSON fields `expected_revision`, `expected_claim_generation`, `host`, and `target`. The worker reads its own `GET /api/v1/projects/{project_id}/workers/{worker_id}/wake-location` using a connector credential with project read access explicitly bound to that worker. It passes the response's `revision`, `claim_generation`, `host`, and `target` to the instance administrator; the first two map to `expected_revision` and `expected_claim_generation`. The worker refreshes the same read after approval to see the new generation and `host_wake: true`. Administrator or manager access alone does not grant this self-read. The manager's `GET /api/v1/projects/{project_id}/wake/claims/{worker_id}` revalidates an existing approved delivery against its known host, generation, and attention sequence; it does not supply the enrollment revision. Previously saved claims are not automatically approved. The worker view shows the saved chat and says messages wait until the claim is approved.  Clearing
or changing a claim invalidates approval, and each new approval starts delivery
at that point without replaying earlier attention. One host/chat destination
cannot have two approved workers. Merely knowing its coordinates is not proof.

Run the Unix/WSL host helper as the same OS user as Codex, using a native
FireController profile bound to one project with management permission. For
example, from the repository root:

```sh
go build -o /tmp/fc-wake ./tools/wake
/tmp/fc-wake --profile-file /path/to/profiles.json --profile project-manager
```

For the systemd user service, set `FC_WAKE_PROFILE_FILE` to the profiles file and `FC_WAKE_PROFILE` to the selected manager profile, then run `sh tools/wake/install.sh`. It verifies both arguments with the new helper before installing it. The unit retains the file path and profile name.

Run one helper per selected project and host. The helper subscribes to a
project-manager host feed; ordinary worker/project event subscriptions are
unchanged. The feed transmits only eligible wake coordinates, not message or
job contents. Before a local enqueue the helper checks that the exact attention
and claim are still valid for the same worker, project, host and generation.
Paused/retired workers, superseded locations, and no-longer-pending work are not
eligible. Clearing, replacing, or pausing a claim takes effect on the next
check; a wake that already passed its final check can still enqueue afterward.
There is no recall or strict handoff fence. The host cursor still advances
past events it observes while their worker is paused, so that worker cannot
block other workers on the host. Resuming does not backfill those skipped
wake notifications. The original messages and jobs are not acknowledged or
changed and remain available in FireController.

## Moving a binding without a late wake from the old helper

For a coordinated handoff, pause the worker and stop all Codex wake helpers
serving the old project/host. Stop gracefully and wait for both the helpers and
any in-flight `codex queue` child processes for the old binding to exit before
clearing or replacing it. If a helper was forced to stop, separately verify its
queue child is no longer running; the parent exiting does not prove that. Do not
interrupt unrelated queue work. A pause or clear alone is not the barrier. If
any old helper or its queue child cannot be accounted for, do not claim an
exclusive handoff. A reminder already accepted
by Codex, including one whose enqueue result was uncertain, cannot be recalled.

Once the new binding is verified, resume the worker and restart the helper
under its normal project/host configuration. Stopping a helper affects all
workers it serves; it does not discard their original FireController work. Keep the
helpers stopped if rolling back to a Controller build without destination
approval; that build cannot enforce the approval boundary.

The helper starts at the current head; it does not replay old messages or jobs
on first setup. It persists its cursor and current batch together in local state
and coalesces pending attention per worker. After a restart it does not retry an
enqueue whose outcome is uncertain; Codex queue does not expose an idempotency
receipt. A crash exactly at that boundary can lose a notification, but does not
acknowledge the original message or job. Those remain available in FireController.

Separately, persisted attention is eligible for restart delivery only while its original event is at most seven days old. Revalidation drops older candidates without attempting to enqueue them, even if the binding is unchanged and the message is still unacknowledged or work remains assigned. This is expiry before enqueue, not an uncertain enqueue, and does not remove or acknowledge the original work. After an outage longer than seven days, check remaining inbox messages and assigned jobs directly in FireController.

The delivery is one fixed reminder to check the inbox and assigned jobs, never
content supplied by a job or message. It does not open new chats, start arbitrary
programs, send a digest or steer a running turn. When the same user's local
Codex control socket is available, the helper ensures the selected existing
chat is loaded so it can process its queue. A temporary load failure can get
one retry with its own short timeout; this never runs the queue command again.
Before sending the local request, the helper verifies that the connected socket
peer is the current user (Linux, macOS, and FreeBSD). This verifies the OS
account, not the peer executable. If the platform cannot verify the peer, or
the app-server is unavailable, the wake remains queued until the chat opens.

## Read-only fleet report

Use `fc workers wake-report [--hours N] [--limit N] [--worker ID]`, the MCP
`fleet_wake_report` tool, or `GET /api/v1/projects/{project_id}/wake/report`.
The CLI and MCP select only their bound project; the HTTP route selects the
project in its path, subject to the request's project read authorization. The
interval defaults to 24 hours (1–168) and the ranked result limit defaults to
50 (1–100).

This reads at most the newest 10,000 retained project events and 10,000 current
wake locations. Managers receive a true/false `scan_limited` value; project readers
receive null (unknown) unless the visible wake-location limit was exceeded, so
private event volume is not disclosed. `omitted` counts only ranked rows within
the scan. The report never advances event cursors, changes approvals, marks
receipts, or attempts delivery. As with other authorized project requests, an
eligible bound worker request may update the service's bounded in-memory
contact tracker (last seen and attachment for the request lifetime). That
contact observation is not wake or delivery evidence. Current state is not
evidence of historical eligibility. Attempted and delivered counts and next fire are
explicitly unknown. Project readers see retained job-ready counts and their
first/last event times, visible related job IDs (if the job still exists),
worker configuration/pause/retirement status, and current assignment/job
flags. They do not receive message causes, sender IDs, sample resource IDs,
destination details or private inbox flags. Project managers additionally
see retained peer attention metadata and destination details, never message
bodies or pause reasons.

## Staged missing-chat handling

When a claimed chat does not exist on this host, the staged notifier tells
the coordinator once per claim. It rechecks the original claim and tries the
last chat that took a wake here for that worker. The helper saves one such
chat per worker, so it can fall back only when that chat is the same kind as
the missing one. The wake explains how to correct the claim. If the report to
the coordinator fails, the helper retries the report alone every minute. If another worker in the same project also has
that chat saved, the notifier leaves the wake pending. Codex usage and quiet
hours still apply. A failed fallback leaves the wake pending too. The current
executable still uses the host loop described above.

The notifier reads the claim again just before each send, including a retry,
and holds the wake if the claim changed. A restarted Claude session gets five
minutes to come back before the helper restarts it again, and that time counts
towards the failed-wake alert.

After a reminder, the notifier retries a failed save every minute without
sending another wake. A restart before the save succeeds can repeat a
reminder. If a launch command exits but its output times out, the result
is unknown. Check the existing chat before retrying.

## Staged usage checks

The current executable runs the single-project Codex host loop. It does
not start the Claude usage timer, send the usage notices or track job
reminders with the turn checks described below.

The helper ignores a cached Claude reading with invalid usage windows.
The optional Claude usage timer stops on reported model use, a charge or
output over 1 MiB. The helper discards the reading and saves a stop marker.
If the marker cannot be saved, the timer stops only until the helper next
starts, and a restart could run the command and be charged again. Turn off
`claude_usage` before restarting the helper in that case. Check the installed
command before clearing the marker. If a timeout cuts
off a report before the helper detects use, a charge or overflow, the timer
retries after 15 minutes. The missing data could hide a charge.

A new exhausted reading without a reset time replaces the old estimate.
A failed read then keeps the hold in place. The helper checks quiet hours
before sending each direct usage notice. It sends notices in the background,
one at a time, so a coordinator chat that stalls does not hold up any wake. A recovery that is still due when
another hold starts waits for the next recovery, once per chat.

Before sending a Codex usage recovery notice, the helper looks up the
original chat. If a profile or lookup fails, the notice stays pending. If the lookup
shows that the chat moved, paused or lost its coordinator role, the helper
drops the notice without redirecting it.

If the helper cannot confirm a turn within 30 minutes, it keeps job reminders
for another check. A direct worker retains the count and a host helper
rechecks the original job IDs. The timeout alone does not start a usage hold.
A matching turn still running at the last check counts as delivery.
