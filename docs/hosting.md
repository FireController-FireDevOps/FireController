# Hosting and HTTPS

## Supported boundary

One FireController service serves the API, live event transport and embedded browser. Local and remote installations use the same application and project permissions. Hosting remotely does not make private project data public. The optional public projection in [browser privacy](browser.md#privacy-and-public-status) remains unimplemented.

The current daemon accepts only loopback listeners. Remote deployment places a TLS reverse proxy in front of that listener. The Go CLI and local stdio MCP adapter can use an HTTPS service URL in their private profiles; a remote controller does not require a remotely exposed MCP endpoint. See [client binding](agent-client.md) and [MCP configuration](mcp.md#configure-one-agent-binding).

## A single authoritative installation

Run one active service replica with SQLite on the server's local filesystem. One instance can serve multiple projects; each client retains its explicit instance, project, worker and credential binding. Clients use the API rather than opening the database or requiring a server checkout.

An installation may run on one personal computer or an always-on server. Keeping a local development installation does not make it a synchronized replica of a remote instance. Remote clients depend on network availability and latency; local benchmark results do not establish remote response times.

## Certificates belong to deployment infrastructure

Terminate HTTPS in a reverse proxy such as Caddy or an existing Kubernetes ingress. The infrastructure obtains and renews its certificate through its configured certificate manager. FireController does not implement ACME or require a particular hosting provider.

For a public hostname, configure DNS for the intended server and provision a publicly trusted certificate through that infrastructure. Browsers and agents verify the hostname and trust chain normally. A private LAN installation can instead use a private CA, but each accessing device must trust it explicitly. Never disable certificate verification as an installation step.

Keep project authentication enabled behind the proxy. Preserve the public Host header and forward authorization, instance, worker and browser-session selector headers unchanged; do not put credentials in URLs or proxy access logs. Both local and remote access follow the same server authorization checks. Forward Set-Cookie responses and browser cookies without exposing them in logs; the [browser session API](local-api.md#browser-sessions) uses Secure cookies on public hostnames even when the application receives loopback HTTP from its TLS proxy.

For a standalone host where Caddy owns the HTTP/HTTPS ports, the proxy configuration can be:

```caddyfile
controller.example.com {
    reverse_proxy 127.0.0.1:8080 {
        flush_interval -1
    }
}
```

Replace the example hostname with the operator's configured hostname. Existing ingress installations can provide the equivalent routing and certificate lifecycle. In Kubernetes, a proxy in the same pod can reach the daemon's loopback listener while exposing only the proxy through a ClusterIP service. The application data volume belongs only to the controller container. Keep the deployment separate from disposable preview namespaces and cleanup.

## GitHub webhook route

An instance that receives [GitHub webhooks](github-observation.md#github-webhook-hints) needs the [Nginx location](../examples/github-webhook.nginx.conf) for exactly `/api/v1/hooks/github`; other proxies need the same two settings. It allows bodies of 26 MB, because one push of many commits can be several megabytes, GitHub's own limit is 25 MB, and GitHub never resends a refused delivery. Keep the smaller limit on every other path. It also passes the body on without buffering it to disk: on the managed host the proxy has a 32 MiB temporary volume, and filling that evicts the pod. The proxy's own refusals never reach the daemon, so they show only in the repository's webhook delivery list on GitHub. Reloading Nginx applies the change without a restart.

## Persistence, streams and updates

Use an owner-private persistent data directory and one controller writer. A deployment update must stop the predecessor before starting its replacement; a one-replica rolling deployment can still overlap writers, so use a replacement strategy that prevents that overlap. Readiness checks use `/readyz`; provider outages do not make local coordination unready.

During shutdown the daemon waits one second before its additional cleanup closes spare connections still in the unused state. This is cleanup timing, not a grace period for starting requests: the HTTP server may close a connection without serving its first request once shutdown begins. Active requests keep their normal shutdown budget.

Before reusing or moving a data directory, stop the predecessor and verify its
locally owned review processes have stopped as well. A replacement running as
PID 1 does not prove termination in the predecessor's process namespace.
A CLI attempt with unproven exit remains held after restart. Recorded exit proof
continues to free account execution capacity, while the attempt retains its PR
reservation until the result is settled. Preserve unreadable captures and inspect
the original attempt; neither a restart nor a filesystem read failure establishes
that it is safe to release the PR.

A container with a read-only root filesystem also needs writable temporary storage for SQLite operations, including startup migrations. Mount a bounded temporary volume at `/tmp`; keep it separate from persistent data and proxy scratch files. The verified container configuration uses a controller-only 64 MiB memory-backed temporary volume while retaining the read-only root filesystem and non-root identity. A health check on an empty database does not prove that migrations of retained data can run under those filesystem constraints.

The implemented browser feed uses SSE over HTTPS. Disable response buffering and allow idle intervals longer than its fifteen-second transport keepalive at every proxy. Verify actual frame delivery through the deployed route; a successful page load alone does not prove streaming. WebSocket remains unimplemented. Remote MCP is a separate opt-in Streamable HTTP route enabled by `--remote-mcp-origin`. Follow the [remote MCP transport and rollout contract](remote-mcp.md#transport-and-execution) for the canonical Host and Origin checks, POST response streaming, route limits and qualification. Verify buffering and upstream timeouts on the installed `/mcp` route; the browser SSE settings do not qualify it.

Before relocating an instance, stop its existing writer, capture a consistent database snapshot and required private files, and verify integrity, identities and retained records at the destination. Switch clients only after destination checks pass and keep the predecessor stopped. A stale predecessor is not a rollback database after new writes reach the destination. The [architecture recovery contract](architecture.md#storage-operations-and-growth) owns disaster restore, credential rotation and fencing; a planned relocation is distinct from disaster restore.

Local [operator backup, inspection, inactive restore and managed scheduling](backups.md) are implemented. Remote/browser backup controls and automatic off-host transfer remain unimplemented. A migration backup does not establish an installed recurring backup policy or off-host durability.

## Startup schema migrations

A new database enables SQLite incremental reclamation before creating its first table. Startup preserves the reclamation setting of an existing database.

`fcd --schema-migration-timeout DURATION` selects a positive startup budget of at most `24h`, defaulting to `30s`. The value is validated before filesystem work or operator credential loading. The intended design is one current baseline schema, with a single upgrade step for each live version change until it is installed. That design is not yet implemented: this revision initializes the base and then installs domains in separate transactions, and older domain stamps are refused rather than upgraded. The budget applies separately to each such step, including its statements and metadata update. This is not a total daemon startup deadline; it does not change base initialization, live writes, HTTP requests, provider work or backup-command deadlines. The option is process-local and does not change stored configuration. Parent cancellation or an earlier parent deadline still stops the work.

Each step is one exclusive transaction with no intermediate commits. A failed step rolls back its new schema and version metadata together; domains completed earlier in startup may already be committed. The daemon does not listen until all required schemas complete. A timeout after exclusive work begins reports `schema_migration_timeout`; admission or lock contention retains `overloaded`. Preserve the installation and diagnostics for investigation, especially if rollback cannot be confirmed. The timeout alone does not establish corruption.

After diagnosing a timeout, confirming rollback and checking storage/resources, an operator can retry with an explicit larger budget, for example `fcd --data-dir /private/firecontroller --schema-migration-timeout 10m`. The failed step restarts from the beginning. Increasing the budget does not repair invalid retained authority, remove records or bypass validation. Preserve the single-writer replacement strategy and the [validated backup and inactive-restore procedure](backups.md) when recovery is needed.

### Databases from older versions

The main-branch database slices temporarily retain base schema version 8 while removing the converter. Main is not deployed; the deployed develop application remains at base version 7. The third database slice restores base version 7. Treat these intermediate slices as review steps, not standalone releases. The final replacement follows the existing [retained-copy rehearsal and its qualification limits](backups.md#storage-schema). Exact whole-catalog comparison is a separate owner qualification and is not established by startup, backup inspection or rehearsal.

This release requires the current base version and supported installed domain versions and validates their known definitions. It converts no older layout, including installed user-version-7 databases. Invalid known schema can refuse startup with `schema_invalid`; unsupported version stamps refuse with `schema_unsupported`. Startup still tolerates some additional objects, so successful startup does not establish exact whole-catalog equality or backup compatibility. The daemon does not listen after a refusal.

Startup opens an existing database to check it. If SQLite finds a hot rollback journal, it can recover that journal before the refusal, so don't use startup as a read-only compatibility check.

If startup refuses a database, keep it stopped and preserve it with its diagnostics. Don't rewrite version stamps or change the catalog by hand to make it look compatible. Keep an unchanged older installation on its exact matching build only after verifying its catalog and state were not changed. A failed startup may have committed an earlier domain before refusing a later step, including the [named CI watch domain](ci-wait.md#durable-success-notice-operator-opt-in-off-by-default). If any change occurred or an unchanged installation cannot be verified, keep the changed data stopped and preserved; recover using the verified pre-enable backup and its matching build in a separate destination. Before replacing any installation, stop its writer, use the matching tooling to [create and inspect a backup offline](backups.md#operator-commands), and keep the bundle and that build together. That pair is a rollback point, without writes made later; it isn't evidence that the replacement can open the source.

## Executed deployment proof

The original single-server deployment used source `648c363a34ea52ffa36573260802602f2adf8745` and packaged `fcd` SHA-256 `c7cf7b8f18174108d154e4c5d5dde0154fa477a2fc05efa436a28464d98ee3a7`. Existing ingress and cert-manager passed publicly trusted HTTPS checks with that service and embedded browser. This build preceded persistent browser sessions; the following original deployment checks do not establish the cookie flow. Desktop and 390px browser checks exercised project connection, retained merged/open review history, real run details, workers/jobs and read-only Refresh. They observed no browser writes, credential persistence, JavaScript/CSP errors or overflow. A viewport check is not proof from a physical phone.

Actual HTTPS API checks verified authentication, read-only grant enforcement and instance mismatch rejection. The event stream delivered its initial frame and a keepalive after 15.5 seconds through the deployed proxies. Packaged CLI and stdio MCP reads succeeded against the HTTPS endpoint; three CLI reads took 1.16–1.23 seconds from the test machine. These small observations are not throughput or latency guarantees.

The relocation retained every table count and instance identity. A controlled application restart retained the same records and passed readiness again. The host was updated and rebooted before the application deployment; a second full-host reboot after relocation was not performed. This operational proof does not establish automatic backup, failover, native provider dispatch or production-scale capacity.

A later deployment used source `55be5a689717458ae25b8c376a80dda95f5abbca` and packaged `fcd` SHA-256 `8f4b3414400b73da4df455671e9e0669df771656bce03fb6e07f18b53ce3739a`. Trusted-HTTPS desktop and 390px Chromium checks exercised queue, run-detail and worker-stream reload, Refresh and Disconnect, with 118 deliberate browser requests. They verified Secure HttpOnly cookies, absent credential storage and no session resurrection after Disconnect through the deployed proxies. Focused backend tests cover absolute 24-hour expiry; the browser proof did not wait 24 hours or use a physical phone.

Runtime `48fdb5f87de86ec96c955603d7d02d24a8510bed` was later deployed from a verified immutable image after stopping the predecessor and independently inspecting a canonical pre-migration backup. All twenty preexisting table counts, instance identity and event sequence were preserved; forward migrations produced forty-one tables, with integrity and foreign-key checks passing. The first container startup failed because SQLite needed temporary storage; the same exact image failed in an isolated read-only container and passed when only a bounded `/tmp` mount was added. The controller-only temporary volume corrected rollout without replacing the database or weakening its read-only root filesystem.

Sixteen HTTPS API checks and desktop/390px Chromium checks then passed for instance/grant enforcement, jobs/checkpoints, stored review detail, sessions/reloads, Refresh and Disconnect. The browser made 201 requests: 195 reads and six session exchanges, with no other successful writes, JavaScript/CSP errors or overflow. A dedicated stream delivered its initial frame in 272 ms and a keepalive about 13.5 seconds later through the deployed proxies; this proves observed streaming, not exact heartbeat scheduling. The site remained QA with retained imported observations, without provider dispatch, a configured backup schedule, physical-phone testing or operational cutover.

### Recovery-generation QA upgrade

Runtime `3df710996276910811968faf81ef6132a8ddfb7d` was subsequently installed from its verified immutable image. Before the base-schema 1→2 migration, the predecessor was stopped, a canonical backup was exported, and independent local inspection reread the snapshot against the stopped source. The migration preserved instance/signing identity, original receipt bytes, all application-table counts and retained history. Receipt origins were added consistently; the only other changed row content was the managed-state owner stamp. Durable source bytes stayed unchanged through backup, inspection and the final pre-apply check. The existing non-root identity, read-only root filesystem, bounded temporary storage and replacement strategy were retained.

Fifteen trusted-HTTPS API checks and desktop/390px Chromium checks passed for authentication, instance/grant enforcement, stored jobs/checkpoints/reviews, session reload, Refresh and Disconnect. The deployed SSE route delivered its initial frame and an idle keepalive. All four screenshots were inspected without a concrete visual defect; the browser checks reported no errors or horizontal overflow. This is installed QA proof for the exact `3df7109` artifact, separate from the later `ba78122f627f94d284da395396eb0fbdf703e179` full-check build described in [backup proof](backups.md#proof-status-and-limits). The old working controller remains primary pending human GUI review. Stored imports remain historical observations, without automatic live synchronization. Recurring backups, provider resumption, off-host durability, fleet capacity, physical-phone testing, human acceptance and operational cutover are not established.

### Job progress QA upgrade

Runtime `93ad696dbd09d46506e4f6a4ebe3e891e170e957` was installed after its full check/build and six packaged primary-job groups passed. A stopped-source backup was exported and independently inspected locally before startup. Jobs schema two advanced to four, adding five empty tables while preserving all forty-one existing table counts, all forty non-metadata table row hashes, full receipts, identities, history and events. Only the jobs schema value changed in metadata; base schema two and every other metadata value remained unchanged. One ready replica retained the existing security, temporary storage, proxy and node settings.

Twenty HTTPS API groups and desktop/390px Chromium checks passed for the retained views, sessions, current checklist, empty update/checklist archives and primary-job defaults/history. Archives loaded only when opened and stayed closed after reload. The dedicated SSE route delivered an initial frame and idle keepalive; all four screenshots were inspected without a concrete defect, and browser checks reported no JavaScript/CSP errors or horizontal overflow. These installed checks made no successful domain mutations or provider requests. The old controller and site remain primary; native data remains an imported historical observation pending implementation completion and human GUI acceptance. This checkpoint does not establish installed nonempty progress mutations, physical-phone behavior, provider execution or fleet capacity. [Local packaged proof](worker-focus.md#executed-proof-and-limits) exercises the mutation paths separately.

### Retained-data container upgrade check

Before the appearance/coordination QA update, the exact `265af4a5bc48f354516ee73bc578e586f4d2fcde` image passed a disposable historical-data upgrade and restart in 6.275 seconds. The genuine inactive backup first reached the existing 46-table jobs-schema-four baseline under the previous exact image, then advanced to 56 tables and jobs schema six under the candidate. All three daemon starts used UID/GID 65532, read-only root, isolated networking and bounded 64 MiB temporary storage. Existing non-metadata rows, full receipts, signing/instance identity, events and managed state remained exact; only the three selected schema metadata keys changed, and ten new tables remained empty. Integrity and foreign-key checks passed, and restart preserved every aggregate. Source and historical inputs were unchanged; all owned containers and copied data were removed.

An earlier fixture attempt stopped before any daemon start because it expected an empty supplementary-group list; Docker actually repeated the selected primary GID 65532. The corrected fixture requires that exact identity with no foreign group, while the separate host namespace reader retains its own empty-group requirement. The failed attempt remains recorded. This is selected historical-data local container proof, separate from the fresh live baseline, installed HTTPS/browser checks and operational cutover. This container run does not establish native Windows/macOS execution; the [native platform gate](../tools/packagedsmoke/README.md#native-platform-gate) records that separate runner proof.

### Appearance and coordination QA upgrade

Runtime `265af4a5bc48f354516ee73bc578e586f4d2fcde` was installed from its verified immutable image after the full combined check/build. A fresh preflight verified the predecessor and absence of native work requiring recovery; a stopped canonical backup was exported and independently inspected locally against the complete stopped source before apply. Jobs schema four advanced to six, adding map/presentation schema one and ten empty tables. All 45 existing non-metadata table counts and full row hashes remained exact, including receipts, auth, identity and history; metadata gained only the two new component keys and changed the jobs version. Events and capture inventory were preserved. The same single-writer replacement, non-root identity, read-only root, bounded temporary volume and proxy/node settings remained in place.

Twenty-nine trusted-HTTPS API checks and desktop/390px Chromium checks passed for retained reviews/jobs, explicit pause/focus defaults and histories, empty notes/map, implicit appearance, scoped links, Refresh, same-cookie reload and Disconnect/reset. Both the incoming-message and independent project-metadata streams delivered initial frames and idle keepalives through the deployed proxies. The browser made 238 requests: 234 reads and four session exchanges, with no successful domain mutations or observed browser errors. All eight screenshots were inspected. Two initial Notes captures showed a transient loading state; a separately preserved narrow follow-up awaited the fresh notes response and settled empty panel at both widths, then inspected two new captures. That follow-up made twenty reads and four session exchanges, with complete owned cleanup. No product change or full-case rerun was needed.

This remains QA with imported historical review observations. The old working controller/site remain primary pending human GUI acceptance and migration/cutover proof. The later source-policy CI-inventory isolation fix has separate source/validation evidence and is not part of this pinned installed artifact. Installed nonempty theme/note mutations, provider execution, physical phones, fleet throughput, human GUI acceptance and operational cutover remain unproven; local controlled matrices cover the nonempty browser paths.
