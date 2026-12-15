# Codex worker wake delivery

The enrollment tools bind a worker to an **existing Codex chat** on its own host.
Run the claim from the chat's own FireController worker binding, using the chat's
actual thread ID and the hostname visible to the Codex process. Reading, replacing
or clearing a location requires a connector credential explicitly bound to that
worker in the project. Selecting a worker for request attribution on an ordinary
project credential does not grant enrollment authority. The native project-manager
profile used by the host helper is separate from enrollment.

Run the Unix/WSL host helper as the same OS user as Codex, using a native
FireController profile bound to one project with management permission. For
example, from the repository root:

```sh
go build -o /tmp/fc-wake ./tools/wake
/tmp/fc-wake --profile-file /path/to/profiles.json --profile project-manager
```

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

The helper starts at the current head; it does not replay old messages or jobs
on first setup. It persists its cursor and current batch together in local state
and coalesces pending attention per worker. After a restart it does not retry an
enqueue whose outcome is uncertain; Codex queue does not expose an idempotency
receipt. A crash exactly at that boundary can lose a notification, but does not
acknowledge the original message or job. Those remain available in FireController.

The delivery is one fixed reminder to check the inbox and assigned jobs, never
content supplied by a job or message. It does not open new chats, start arbitrary
programs, send a digest or steer a running turn. When the same user's local
Codex control socket is available, the helper ensures the selected existing
chat is loaded so it can process its queue. Otherwise its wake can wait until
the chat is opened.
