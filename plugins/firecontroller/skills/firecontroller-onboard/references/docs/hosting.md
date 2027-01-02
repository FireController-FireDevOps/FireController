# Hosting and HTTPS

**In short:** run `fcd` on one machine with a local data directory. To reach it from other machines, put an HTTPS reverse proxy in front of it; agents and browsers then use the HTTPS address. The rest of this page is the detailed reference.

## Supported boundary

One FireController service serves the API, live event transport and embedded browser. Local and remote installations use the same application and project permissions. Hosting remotely does not make private project data public. The [public project website](public-site.md) implements an explicit opt-in projection; private hosting or a service upgrade alone does not publish project data.

The daemon always listens on loopback, and never terminates TLS itself. Remote deployment places a TLS reverse proxy in front of it: on the same host or in the same pod against that listener, or elsewhere against a [second listener](#proxy-listener). The Go CLI and local stdio MCP adapter can use an HTTPS service URL in their private profiles; a remote controller does not require a remotely exposed MCP endpoint. See [client binding](agent-client.md) and [MCP configuration](mcp.md#configure-one-agent-binding).

The [container runtime guide](container-runtime.md) provides the supported Linux/amd64 image build, Git HTTPS dependencies and private-volume run configuration. The image’s default command listens on `127.0.0.1:8081`; set the proxy upstream to the daemon’s actual `--listen` address. Native hosted reviews require Git even when no provider CLI is installed.

## A single authoritative installation

Plain HTTP browser connections use HTTP/1.1. Chromium typically limits an origin to six simultaneous connections; each open live view can retain one project stream and another for a selected inbox. Enough simultaneous live views can therefore block further browser navigation even while the API remains healthy. Close extra live views or serve the installation through a TLS proxy that negotiates HTTP/2, which multiplexes those streams. This is a browser transport constraint, independent of project authorization and the eight-session cookie-retention policy. A focused Chromium check reproduced six active HTTP/1.1 project streams blocking a seventh document, with direct API access still successful and navigation recovering after one view closed. The hosted deployment negotiated HTTP/2 in the corresponding check. Ordinary hidden-tab lifecycle behavior and physical-device limits were not established by that experiment.

Run one active service replica with SQLite on the server's local filesystem. One instance can serve multiple projects; each client retains its explicit instance, project, worker and credential binding. Clients use the API rather than opening the database or requiring a server checkout.

An installation may run on one personal computer or an always-on server. Keeping a local development installation does not make it a synchronized replica of a remote instance. Remote clients depend on network availability and latency; local benchmark results do not establish remote response times.

## Certificates belong to deployment infrastructure

Terminate HTTPS in a reverse proxy such as Caddy or an existing Kubernetes ingress. The infrastructure obtains and renews its certificate through its configured certificate manager. FireController does not implement ACME or require a particular hosting provider.

For a public hostname, configure DNS for the intended server and provision a publicly trusted certificate through that infrastructure. Browsers and agents verify the hostname and trust chain normally. A private LAN installation can instead use a private CA, but each accessing device must trust it explicitly. Never disable certificate verification as an installation step.

Keep project authentication enabled behind the proxy. Preserve the public Host header and forward authorization, instance, worker and browser-session selector headers unchanged; do not put credentials in URLs or proxy access logs. Both local and remote access follow the same server authorization checks. Forward Set-Cookie responses and browser cookies without exposing them in logs; the [browser session API](local-api.md#browser-sessions) uses Secure cookies on public hostnames even when the application receives loopback HTTP from its TLS proxy.

For a standalone host where Caddy owns the HTTP/HTTPS ports, the proxy configuration can be:

```caddyfile
controller.example.com {
    reverse_proxy 127.0.0.1:8081 {
        flush_interval -1
    }
}
```

Replace the example hostname with the operator's configured hostname. Existing ingress installations can provide the equivalent routing and certificate lifecycle. In Kubernetes, a proxy in the same pod can reach the daemon's loopback listener while exposing only the proxy through a ClusterIP service. The application data volume belongs only to the controller container. Keep the deployment separate from disposable preview namespaces and cleanup.

## Proxy listener

`--proxy-listen IP:PORT` (off by default) adds a second listener for a TLS proxy that runs elsewhere, such as a cluster's ingress, so no proxy is needed inside the pod. In a pod use `0.0.0.0:PORT`. It serves the same handlers as the loopback listener, with these request body limits on top of each handler's own:

| Path | Limit |
| --- | --- |
| `/mcp` | 2,064 KiB |
| `POST /api/v1/projects/{project_id}/jobs/{job_id}/files` | 2,052 KiB |
| `/api/v1/hooks/github` | 26 MiB |
| everything else | 256 KiB |

Allow at least these body sizes at any upstream proxy too. A [job file](job-files.md) needs room for base64 and JSON. On a streaming proxy, allow 30 seconds for the body to arrive and time for the reply. The example Nginx `client_body_timeout` measures a pause between reads.

Everything that can reach the address can try to sign in, and traffic to it isn't encrypted. Only a private network may reach it, and the public must only ever get the proxy's HTTPS address. The proxy must keep the public Host header, not buffer responses, and allow 935 seconds for a quiet response. The Nginx locations below are only for a proxy that uses the loopback listener.

A proxy written in Go, such as Traefik, can close its connection to the daemon while a quick reply is still arriving ([Go issue 40747](https://golang.org/issue/40747)). So the daemon sends a reply to a request with a body in one piece when it is finished within 20 ms of its first flush. A slower one, or one over 1 MiB, streams as usual.

## Persistence, streams and updates

Use an owner-private persistent data directory and one controller writer. A deployment update must stop the predecessor before starting its replacement; a one-replica rolling deployment can still overlap writers, so use a replacement strategy that prevents that overlap. Readiness checks use `/readyz`; provider outages do not make local coordination unready.

Before reusing or moving a data directory, stop the predecessor and verify its
locally owned review processes have stopped as well. A replacement running as
PID 1 does not prove termination in the predecessor's process namespace.
A CLI attempt with unproven exit remains held after restart. Recorded exit proof
continues to free account execution capacity, while the attempt retains its PR
reservation until the result is settled. Preserve unreadable captures and inspect
the original attempt; neither a restart nor a filesystem read failure establishes
that it is safe to release the PR. A CLI run that the daemon itself cancelled,
with a recorded exit receipt, is settled automatically without credit.

A container with a read-only root filesystem also needs writable temporary storage for SQLite operations, including startup migrations. Mount a bounded temporary volume at `/tmp`; keep it separate from persistent data and proxy scratch files. The verified container configuration uses a controller-only 64 MiB memory-backed temporary volume while retaining the read-only root filesystem and non-root identity. A health check on an empty database does not prove that migrations of retained data can run under those filesystem constraints.

The implemented browser feed uses SSE over HTTPS. Disable response buffering and allow idle intervals longer than its fifteen-second transport keepalive at every proxy. Verify actual frame delivery through the deployed route; a successful page load alone does not prove streaming. The optional [remote MCP endpoint](remote-mcp.md) requires its own route and installed proxy proof. WebSocket transport remains unimplemented.

## One-command deploy and its settings

`python3 tools/deploy/deploy.py` validates a clean, pushed `develop` checkout and joins the target host's deployment queue over SSH. At the front of that queue, it resolves the current `origin/develop`, which must still contain the starting commit. Before building, it takes the workstation's [machine lock](https://github.com/FireController-FireDevOps/FireController/blob/559bc45604cc968a1293e959c3ed74df241752f9/tools/ci/README.md#machine-lock) and refreshes the selected tip. An ordinary deploy prints `already live` and exits when the ready deployment and its verified helper selection agree on that revision or a descendant, and the postflight for the live revision has finished. Postflight is the host unit install (restore proof, offsite batch settings) and this machine's client refresh. The host records `operator-health-tools/postflight-source` as its last install step, and the workstation records `deploy-postflight/<host>.json` under `~/.local/state/firecontroller` once its refresh finished. When either receipt is missing for the live revision, the deploy runs only that revision's postflight from a worktree pinned at it, with no rollout or CI wait, and fails until it finishes. A skills plugin publication that did not finish is part of that retry. If it cannot confirm the live revision, it builds and deploys. Explicit recovery, configuration changes given on the command line and `--redeploy` always reach the host; the saved settings alone never do.

The machine lock covers local image, binary and package preparation. It is available to local checks during the live-revision probe, upload, snapshot, migration rehearsal and drain. The single queue for the configured host staging root remains held, and `tools/deploy/deploy_host.py` independently locks the rollout, helper generation and backup phase. The host also refuses a release if another deploy finished after this one joined the queue, for example because its queue session dropped. Deploy output reports phase durations for local preparation, upload, host custody waits, snapshot, rehearsal, helper staging, drain, rollout and readiness.

After a verified rollout the same command brings this machine up to the deployed revision: it installs this release's client bundle exactly as a [client update](client-updates.md) does on any other machine, the [wake helper](worker-wake.md) included where it is installed, then moves launchers that pinned an older release to `current` and installs the operational skills. Open chats keep their running `fcmcp` and loaded skills until restarted; the command says so. A local step that fails is reported and does not undo the server deploy.

By default a deploy [requests cooperative backup cancellation](backups.md#coordinated-storage-phases) before bulk host writes. It starts receipt only after it acquires custody. A deploy waiting for custody for 45 minutes reports its lease and observed holder through [instance health](instance-health.md#detectors).

`host`, `url` and `instance_file` are required. Every other setup-specific value has a default and can be changed in the JSON settings file, `~/.config/firecontroller/deploy.json` (or `--settings PATH`, or `FIRECONTROLLER_DEPLOY_SETTINGS`). Unknown keys are refused. `--host` still overrides `host`.

| Key | Default | Meaning |
| --- | --- | --- |
| `host` | required | SSH target of the server |
| `deploy_root` | `/root/firecontroller-deploy` | staging folder and deploy lock on the server |
| `data_root` | `/var/lib/firecontroller` | server data: database (`data/`), snapshots, backup helper (`operator-offsite-v1/`), health and restore-proof files |
| `instance_file` | required | file on the server holding the instance ID |
| `url` | required | public origin used to verify the rollout |
| `kubectl` | `["k3s", "kubectl"]` | kubectl command on the server |
| `namespace`, `deployment` | `firecontroller` | Kubernetes namespace and deployment |
| `keep_snapshots` | `2` | pre-deploy database snapshots kept |
| `cancel_running_backups` | `true` | ask managed and offsite backups to stop cooperatively when deploy needs custody. `false` waits for them to finish |
| `go` | Go on `PATH`, else newest `~/sdk/go*/go/bin/go` | Go used to build the client bundles |
| `clients` | see below | client bundles in the image and the local client refresh |

`clients` takes `platforms` (the [client bundles](client-updates.md) the image carries, default `["linux-amd64", "linux-arm64", "darwin-arm64"]`; each adds about 26 MB to the image, and an empty list offers none and needs no Go), `root` (default `~/.local/lib/firecontroller`; the refresh runs only when `<root>/current` is a link), `launcher_dirs` (default `~/.local/bin` and `~/.config/firecontroller`), and `skills`, a list of `{client, scope_root, managed}` scopes for `package-clients.py install-skills` (default: the Claude Code links under `~/.claude/skills` when present). For example, a Windows Codex app reached from WSL adds `{"client": "codex-legacy", "scope_root": "/mnt/c/Users/<name>"}`. `plugin` (`{"branch": "plugin", "remote": "origin"}`) checks the [skills plugin](plugin.md) for changes and updates this machine's plugin installs after the rollout is verified. Deploy builds the client bundles before the server image under the workstation lock and updates the local clients after verification. With the plugin installed, drop the matching `skills` scopes.

The local Docker must use the containerd image store, the default for new installs since Docker 29. The classic store gives a build no digest the server would recognise, and the deploy refuses it.

The SSH push is the current transport. Building the image in CI and having the server pull it from a registry is planned separately.

### Interrupted backup, restore test and deploy work

A deploy, managed backup, retention pass or restore test can stop at any point: a killed process, a lost connection, a reboot. All four follow one rule. Before changing durable state, a run takes the lock its work needs, settles whatever the previous run left, and only then records its own intent and starts. Holding the lock shows that no earlier run is still working. The record says what that run meant to do, and the files or the live deployment say how far it got. So the next ordinary run recovers by itself, and there is no separate recovery command or flag to assert an outcome.

| Work | Recorded before it starts | Settled by the next run |
| --- | --- | --- |
| Pre-deploy snapshot | hidden `.<label>.partial` directory | removed; only a finished snapshot gets its final name |
| Rollout | `pending` in the helper selector: both releases and any review catalog switch | the release that is live and ready is the outcome. Its helper is selected. If the new release never became ready while the old pod kept serving, the deployment is pointed back at the old release. If the new release never arrived, its catalog switch is undone and staged again for the retry, and the drain is lifted |
| Postflight and skills plugin | a receipt per finished step; the client receipt counts only while its client root still selects the live release | steps without a counting receipt run again |
| Managed backup | the bundle ID, in the database | staging is removed; a published bundle whose bytes match its manifest is registered |
| Managed deletion | the bundle row is `deleting` | the listed files that remain are removed; an untouched bundle returns to `retained` |
| Restore test | its `run-*` scratch directory | removed |

Before reading the live deployment, settling a rollout changes an annotation on it. The change rejects late requests from an interrupted deploy, including a replacement, a pause or a return to the previous release. A failed rollout settles in the same run.

Settling stops and keeps the record when it finds something the record does not explain: a live controller that is neither release, one that never becomes ready, a catalog whose previous copy is gone, or files in a half-deleted backup that its manifest does not list. It never deletes files it cannot identify.

### Working on the live host

- **Keep heavy work off it.** Run trials, replays and benchmarks on a private copy elsewhere. If one has to run on the host, limit it with `systemd-run --scope -p CPUWeight=1 -p CPUQuota=50% -p IOWeight=1`. `nice` doesn't protect the controller, which runs in another cgroup.
- **Put hand-made database copies in `<data_root>/database-copies`,** nowhere else, and delete yours when you finish. Every deploy installs this private folder and a rule for systemd's daily clean-up, which removes any file there that nobody has read or changed for two days.
- **When a rollout runs long,** look at the new pod first. The next deploy settles an unfinished one, so avoid undoing it by hand.
- **For slow website reads,** look for `Browser read timing` in the pod log. Each 15-second group shows completed project GETs with a browser session header, cancellations and the slowest request’s elapsed time and database admission time (acquiring the read transaction, including pool wait). Only the route pattern is logged. Streams are excluded. A busy log sink can drop samples.
- **To see what the service is waiting on,** forward port 6060 from the pod's loopback and read `/debug/pprof/goroutine?debug=2` during the slow spell. Pod logs go with each deploy, so save what you need first.

### Zero-gap handover

A deploy keeps the service answering while the new instance takes over. Before 19 Dec 2026 the deployment used `Recreate`: the old pod stopped, then the new pod started and fcd ran its startup, so for about 13 s nobody served (502, then 503 from the ingress).

Now the [rollout helper](https://github.com/FireController-FireDevOps/FireController/blob/559bc45604cc968a1293e959c3ed74df241752f9/tools/deploy/kubernetes.py) uses a rolling update with one surge pod and no unavailable pod, and fcd hands over in this order:

1. The new pod starts beside the old one. fcd binds its loopback listener at once. A gate answers `/healthz` and holds every other request; `/readyz` answers 503 until step 2 passes.
2. fcd runs the read-only checks that need no lock. Today that is the full backup source scan (`ValidateSource`), which was about 70% of startup on the live database. A database with an older schema cannot be scanned yet: the new daemon scans it once it serves (step 5) and stops with the usual refusal if it fails. While a predecessor still serves, fcd also reads its review catalog, GitHub token and webhook secret files as the pod's own user, and exits if it cannot use one, so the old pod keeps serving. Then `/readyz` answers 200 and Kubernetes marks the pod ready.
3. Kubernetes starts stopping the old pod and drops it from the service. Every container in the pod waits 1 s in `preStop` while the ingress catches up, so the old pod still answers the requests already on their way to it. The new pod holds the requests that now reach it.
4. The old fcd gets SIGTERM, shuts down as usual, closes the database and exits. The kernel then releases its lock on `<data-dir>/daemon.lock`.
5. The new fcd was waiting on that lock before its first database open. It takes the lock, opens the database, runs migrations and the startup guards, starts its workers and opens the gate. The held requests are served. A request still held after 30 s gets a retryable 503 with `Retry-After: 1`.

Only one daemon ever has the database open. fcd holds `daemon.lock` for as long as it runs, so a second `fcd` on the same data directory waits instead of writing beside the first. The lock file stays in place. Removing it would let a waiting daemon lock a different file.

Before the drain, the helper runs the new image once in a disposable preflight pod and compares its `fcd --help` with every option the new pod will start with, including those this deploy adds. An option the image does not know stops the deploy there, because fcd exits on it.

An image older than the lock does not take it. The image check runs `fcd daemon-lock-v1` in the disposable preflight pod: an image that takes the lock answers, an older one refuses the argument. The new pod starts beside the old one only when the target image and every image the controller pods actually run take the lock. Otherwise the same replace sets `Recreate`, so a rollback or recovery to an image without the lock, or a deploy over one left running by a manual `kubectl rollout undo`, stops the old pod first. The receipt reports `rollout`, `daemon_lock` and, for such a fallback, `recreate_reason`. After a verified rollout of a lock-taking image under `Recreate`, the helper switches the deployment to the rolling strategy, which starts no rollout itself. The deploy helper of a revision older than the lock refuses the rolling strategy. Rolling back with `kubectl rollout undo` bypasses all of this: use the deploy helper.

After a verified rollout the helper removes the images of older FireController releases, with the hidden `sha256:` name Kubernetes gives each one, so their files leave the disk. It keeps the live release and the two before it, and never touches an image that something else also names. If this clean-up fails, the log says `prune_skipped` and the deploy still counts as done.

If the new pod never becomes ready, the rollout times out and the old pod keeps serving, and the deploy lifts its drain when it settles the failure. A failure after the handover, for example a refused migration, is an outage, as it was with `Recreate`. The [migration rehearsal](#startup-schema-migrations) catches that before rollout. The new release also loads the review catalog (`fcd catalog-check`) before rollout and refuses the deploy when it cannot read it, because a refused catalog crash-loops the new pod (21 Dec 2026). For a catalog the running release cannot read, such as a format change, write it beside the live file as `catalog.json.next`: the deploy checks that file instead and renames it into place just before it replaces the pod, keeping the old one as `catalog.json.previous`, so a rollout refused earlier leaves the live file alone. The image check pod also loads the chosen file, as the controller's own user on its own mount, before anything drains. If the new release never goes live, [settling](#interrupted-backup-restore-test-and-deploy-work) puts the old file back. For any other edit, run the running release's `fcd catalog-check --review-catalog` on the edited copy before replacing the live file.

The handover pause is the `preStop` second, plus the old daemon's shutdown, plus the new daemon's startup after the lock. Two of these can grow, and both are watched:

- **Schema changes.** A migration runs after the lock, so it is inside the pause; a data backfill never is ([online backfills](#online-backfills)). `fcd migrate` reports `schema_changed` and `schema_seconds`. It checks SQLite’s schema counter as well as the stored versions so new tables and triggers count even when the version stays the same. The deploy's rehearsal on the snapshot copy refuses a schema change whose migration takes more than 5 s, before anything changes on the live service. `--accept-migration-pause` (on `deploy.py`) allows it for planned maintenance. On a copy of the 19 Dec live database with a real upgrade step rewound (two tables and an index), the new daemon served 0.11 to 0.23 s after taking the lock; the develop build of the same day took 1.44 s to start, all of it a gap.
- **The old daemon's shutdown.** A signalled daemon logs one `INFO daemon_shutdown` line with the time of each stop step (HTTP, each worker, cache save, store close). The rollout helper follows the old pod's log during the rollout and puts that line in its receipt as `old_daemon_shutdown`, so a slow step shows up at the next deploy. In a local run on a copy of the 19 Dec live database (1.27 GB), through a proxy that switched like the ingress, no probe request failed and the slowest took 0.99 s. The develop build of the same day had 16 failed requests out of 72 in the same run. The daemon logs `daemon handover lock acquired waited_ms=N` when it had to wait.

### Outside monitoring

Nothing on the host reports an outage: a new or rebuilt server depends on the outside monitor noticing that the [controller's signal](instance-health.md#heartbeats) has stopped. Put the monitor's ping address in `health-alive.url`, and check the period and grace time on the monitor's own site. They exist only there, so no backup or deploy restores them. Too long a grace time means a dead server goes unnoticed that long.

## GitHub webhook route

An instance that receives [GitHub webhooks](github-observation.md#github-webhook-hints) needs the [Nginx location](https://github.com/FireController-FireDevOps/FireController/blob/559bc45604cc968a1293e959c3ed74df241752f9/examples/github-webhook.nginx.conf) for exactly `/api/v1/hooks/github`; other proxies need the same two settings. It allows bodies of 26 MB, because one push of many commits can be several megabytes, GitHub's own limit is 25 MB, and GitHub never resends a refused delivery. Keep the smaller limit on every other path. It also passes the body on without buffering it to disk: on the managed host the proxy has a 32 MiB temporary volume, and filling that evicts the pod. The proxy's own refusals never reach the daemon, so they show only in the repository's webhook delivery list on GitHub. Reloading Nginx applies the change without a restart.

## Remote MCP route

Install and verify the [exact Nginx location](https://github.com/FireController-FireDevOps/FireController/blob/559bc45604cc968a1293e959c3ed74df241752f9/examples/remote-mcp.nginx.conf) for the canonical HTTPS host while remote MCP is still disabled in the daemon. Use the installation's loopback daemon port. Keep the outer ingress and proxy on the same Host and body limits, preserve the bearer header, forward `/.well-known/oauth-*` and `/oauth/*` to the daemon for [OAuth sign-in](remote-mcp.md#oauth-sign-in), and disable response buffering for this location. Allow 935 seconds for upstream reads. Sanitize or disable access and diagnostic logging for the route at every hop. A catch-all proxy route can otherwise forward `/mcp` as soon as the daemon enables it.

On the managed development host, use `python3 tools/deploy/deploy.py --remote-mcp-mode enable` after staging the proxy location. The rollout sets `--remote-mcp-origin` to the canonical HTTPS origin without editing the proxy configuration. Routine deployments omit the selector and preserve the existing daemon arguments. For a transport rollback, explicitly block `/mcp` at the proxy, verify denial and run the same deploy with `--remote-mcp-mode disable`. Remove the dedicated route only after the daemon flag is absent and the endpoint is disabled.

Optional [review-result waits](review-execution.md#collecting-review-results) can remain silent for up to 900 seconds. Every proxy must allow that selected wait plus the client/service margin before timing out response headers or upstream reads. For example, a 915-second upstream read timeout accommodates the maximum wait and its five-second request margin. Keep request-upload and header-reading limits independent. SSE keepalives do not protect a separate quiet result-wait request from a shorter proxy timeout.

Before relocating an instance, stop its existing writer, capture a consistent database snapshot and required private files, and verify integrity, identities and retained records at the destination. Switch clients only after destination checks pass and keep the predecessor stopped. A stale predecessor is not a rollback database after new writes reach the destination. The [architecture recovery contract](architecture.md#storage-operations-and-growth) owns disaster restore, credential rotation and fencing; a planned relocation is distinct from disaster restore.

Local [operator backup, inspection, inactive restore and managed scheduling](backups.md) are implemented. Automatic transfer elsewhere is a separate [offsite helper](offsite-backups.md); remote/browser backup controls remain unimplemented. If the server is lost, follow [rebuilding after a lost server](rebuild-lost-server.md).

## Trial start

After the [migration rehearsal](#startup-schema-migrations) and the [review replay](review-replay.md), the deploy starts the new release once on the same private copy of the live database, before anything live changes. It waits for the service to serve, reads the site's front page with its browser files and checks they are the ones this release built, asks the main API reads of every project, then stops it and expects a clean exit. The deploy logs `trial_started` with the times. The deploy repeats the browser file check on the live site after the switch. It ignores only the title and link preview, which the service writes into each page. A failure in the trial stops the deploy with the live service unchanged. `--accept-trial-start 'REASON'` deploys anyway and logs the reason. `--recover-crashloop` only logs a failure, because the live service is already down.

If the server has the [page picture](page-pictures.md) browser, the trial then opens real pages of the copy in it, for up to two minutes: every project's main pages, then the PRs at the front of each review queue. A page that can't read one of the server's answers, or crashes, stops the deploy, and the log names the page. The browser joins the copy's sealed network, with at most one core and 1 GB. If it can't run, the log says `not_run` and the deploy goes on.

The copy can't act on the world. It runs in a network of its own that has no way out, under the replay's low limits, for at most seven minutes. It gets the live controller's options except every file (keys, webhook secret, catalog, alert address, health records) and the backup schedule. Those options are only checked to exist in the new release. The reader signs in with an administrator that exists only in the copy.

What it can't catch:

- anything that needs GitHub, CodeRabbit, a real alert or a waiting agent
- key and catalog files the pod's own user can't read, and faults in the pod's mounts, network or proxy
- options that the same deploy adds
- faults that need load or more than a few seconds, such as a [clean-up pass](database-retention.md)

## Startup schema migrations

`fcd --schema-migration-timeout DURATION` selects a positive startup budget of at most `24h`, defaulting to `30s`. The value is validated before filesystem work or operator credential loading. A new database is created from one baseline schema, which is always the current schema. A schema change edits the baseline, raises the domain's baseline version and adds one upgrade step that brings the live database to that version (no back-compat beyond that); the step is removed once it is live. The budget applies separately to each such step, including its statements and metadata update. Each domain receives a fresh budget; this is not a total daemon startup deadline or a change to base database initialization, live writes, HTTP requests, provider work or backup-command deadlines. The option is process-local and does not change stored configuration. Parent cancellation or an earlier parent deadline still stops the work.

Every domain migration remains one exclusive transaction, with complete retained-authority validation and no intermediate commits. A failed domain rolls back its new schema, derived rows and version metadata together; domains completed earlier in startup may already be committed. The daemon does not listen until all required schemas complete. A timeout after exclusive work begins reports `schema_migration_timeout`; admission or lock contention retains `overloaded`. Preserve the installation and diagnostics for investigation, especially if rollback cannot be confirmed. The timeout alone does not establish corruption.

A valid large retained history can exceed the default. After diagnosing the failure, confirming rollback and checking storage/resources, an operator can retry with an explicit larger budget, for example `fcd --data-dir /private/firecontroller --schema-migration-timeout 10m`. Allow the service manager or orchestrator enough startup time for all domains; the example is not a capacity guarantee. The failed domain restarts from the beginning and reruns all validation, rather than resuming or accepting partial work. Increasing the budget does not repair invalid retained authority, remove records, bypass validation or permit unbounded waits. Preserve the single-writer replacement strategy and the [validated backup and inactive-restore procedure](backups.md) when recovery is needed. Restarting with an unchanged insufficient budget or restoring identical over-budget data can repeat the failure.

A step must stay small enough for that budget on the largest supported history: schema changes and small fixed-size updates only. Filling derived data for existing rows belongs in an [online backfill](#online-backfills), never in the step.

Temporary worker retirement adds an empty lifecycle table and triggers at startup. The SQLite baseline remains version 7 and existing workers keep their untyped state. Keep the verified pre-upgrade copy as a recovery point. It cannot recover later writes. Preserve the latest database and use a matching daemon and backup reader for recovery or a forward fix. Older backup readers reject the new table even at version 7. Upgrade the CLI, reconnect persistent MCP clients and reload open browser tabs before creating or spawning workers.

### Online backfills

A schema change whose derived data must cover rows that already exist runs that work after startup, not inside the startup transaction. The design lives in `internal/core/backfill.go`:

- The upgrade step adds the new schema and appends `core.BackfillPendingSQL(name)`, which writes a `backfill:<name>` pending marker in `metadata` in the same transaction. A new database never has old rows and gets no marker. An absent marker means the backfill is complete.
- From the same release on, every live writer writes the derived data, so only rows older than the step can lack it.
- The backfill is listed in `daemonBackfills()` (`cmd/fcd/migrate.go`). Startup and `fcd migrate` refuse a database with a marker this binary does not list (`schema_unsupported`), or an unreadable one, the same way they refuse a newer domain schema.
- Once the daemon has started every worker, one background runner drives pending backfills in name order. Each batch is an ordinary background write (2 s budget, the shared single writer) that processes source keys after the stored cursor in ascending bytewise order and stores the advanced cursor in the same transaction, so a shutdown, crash or deploy loses nothing and the next start resumes. Batches aim for 200 ms: a slower or failed batch halves its size, quick ones grow back to the backfill's maximum, and the runner leaves the writer idle at least as long as each batch held it. Failures are logged (`backfill_retrying`, at doubling counts) and retried with backoff up to a minute; they never stop the daemon. The last batch deletes the marker and logs `backfill_complete`.
- Reads stay correct throughout: a reader trusts derived data for a key only when `core.BackfillCovered` says the backfill is complete or already past that key, read in the same transaction, and otherwise derives the answer from the source rows as the previous release did. Batches must be idempotent per key, because live writers and retention change rows while the backfill runs.
- Remove the backfill, its marker handling and the readers' fallback once it completed live, like a live upgrade step.

`fcd migrate --backfills` runs pending backfills to completion in the foreground, for planned maintenance on a stopped instance or a copy. It waits 100 ms between reductions in batch size, then retries a single key with increasing delays and returns the error on its fifth consecutive failure. Deploy rehearsal does not pass it, so a pending backfill never lengthens a deploy. Backups and the startup source validation accept a pending marker.

### Catalog compatibility and recovery

Check forward startup, bundle inspection and restore, and restored-instance activation separately. A supported startup migration does not establish that the current backup reader can inspect a historical bundle. Current [bundle inspection and inactive restore](backups.md#recovery-reader-support-floor) require the exact baseline catalog and domain versions; [activation](backups.md#operator-commands) validates the resulting restored copy separately. If a historical catalog has no documented forward path for its exact layout, stop and preserve the original rather than assuming that matching version labels make the layout compatible.

A verified stopped-source backup and its exact matching pre-cutover executable establish a recovery point, not proof that the replacement can open the retained catalog. Check the supported forward step and the retained catalog separately before starting the replacement. Do not start an older executable against the changed database or rewrite schema stamps to make it appear compatible. Preserve the changed copy separately if recovery is needed.

Record each result against the source catalog and the exact executable bundle used to check it:

| Check | What it proves | What it does not prove |
| --- | --- | --- |
| Forward startup on a private copy | This target can open and finish its supported migrations for this retained source. | Inspection of a bundle made by the predecessor, or startup on another source with the same version stamps. |
| Bundle inspection and inactive restore | This recovery reader can inspect the original bundle and restore an inactive copy. | The restored copy can pass today's activation or serving checks. |
| Restored-copy activation | The target can serve that exact restored copy under its activation contract. | Permission to resume provider work, which has its own [release step](provider-resumption.md). |
| Pre-cutover recovery | The exact predecessor can open the preserved, verified recovery point. | The predecessor can open the switched catalog or retain writes made after cutover. |

Use the exact catalog, not just its version label, to qualify an upgrade. Equivalent-looking indexes or views can differ physically. An old retained Delivery snapshot without its queue link, or a retired record without the receipt proving its Delivery ownership, is not repaired by successful inspection or current queue order. Stop at the refused step, preserve the original and the diagnostics separately, and get an explicit forward recovery for that lineage. Do not reconstruct links or receipts from current state. For retained review evidence and explicit policy revisions, see [review compatibility during recovery](releases.md#review-compatibility-during-recovery).

Treat creation of a new catalog as a separate qualification from opening a retained catalog. An empty schema alone does not establish that the file is pristine or that no other process has opened it. Use a private, exclusively owned path for a fresh-catalog test, keep the retained database unchanged, and record which path the test qualified. A fresh-start pass does not qualify concurrent initialization or a retained catalog's reclamation mode.

## Optional history acquisition

## Proof records

Executed proof, QA and validation records for this contract are in [records/hosting.md](records/hosting.md).
