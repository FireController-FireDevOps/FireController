# Build Publication and Deployment

**In short:** there are no tagged releases yet. CI builds a tested container image and native client bundles for each green `develop` and `main` push, and any worker may deploy `develop` with `tools/deploy/deploy.py`. The rest of this page is the detailed reference.

## How to deploy

1. Combine waiting changes. Run full CI on the exact candidate on a `claude/batch-test-*` branch and run `make batch-gate` on that commit. See [build and checks](development.md#build-and-checks) for the gate and local checks.
2. Push that commit to `develop` and wait for its own CI to pass. In a clean checkout at `origin/develop` with SSH access, run `python3 tools/deploy/deploy.py`. Let any rollout already under way finish.
3. Only an urgent live fix can skip the wait. Give `deploy.py --urgent "reason"` a specific reason. It records any skipped checks.
4. If deployment fails, read the [recovery record](hosting.md#interrupted-backup-restore-test-and-deploy-work). Check `helper_state`. A held release needs attention before another normal rollout. Follow the [recovery limits](#review-compatibility-during-recovery) before rolling back.

## Fast pre-v1 development

Pre-v1 development deploys the pushed `develop` commit with one fixed command, run from a checkout with SSH access to the serving node:

```sh
python3 tools/deploy/deploy.py            # deploy origin/develop
python3 tools/deploy/deploy.py --dry-run  # build and check only
```

For an authorized incident recovery, `python3 tools/deploy/deploy.py --recover-crashloop` replaces the sole existing Controller pod only when the API is unavailable and Kubernetes confirms the container is in `CrashLoopBackOff`. It uses the same deployment, backup and helper custody locks, database snapshot and migration rehearsal, isolated candidate start and post-rollout checks. A responding or running Controller needs the normal drained rollout.

[`deploy.py`](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/tools/deploy/deploy.py) requires a checkout with clean tracked files at `origin/develop`. It validates the starting checkout once and follows the [host queue and machine lock contract](hosting.md#one-command-deploy-and-its-settings). It builds and deploys from a private detached worktree of the selected revision. It builds the Linux/amd64 image from the repository [Dockerfile](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/Dockerfile), assembles the versioned installation payload, and records the hashes of the browser build exported from the same image build's `web-assets` stage. The dry run verifies and materializes the same package locally. The host side runs the same steps every time:

1. Stage the small receiver and settings, then take the deploy lock, the stable helper-generation lease exclusively, and the existing shared backup phase lock in that order. On contention, deploy requests [cooperative backup cancellation](backups.md#coordinated-storage-phases) and waits for release. After 30 seconds it withdraws an outstanding request and continues waiting for custody. It reports elapsed time every minute and on acquisition. Each helper takes the generation lease in shared mode before reading the selector and retains it through `execv`. The same deploy runner receives and verifies the package, materializes its exact payload, and imports and verifies the image while holding all three locks. It keeps custody through rollout and removal of the temporary package, payload and partial uploads. The receiver and image import share one SSH session, and the writer subprocesses inherit custody so a disconnect cannot release the locks ahead of them. A stall cannot hold the locks for good either. The host gives up when no byte moves for 2 minutes, when the whole upload takes over 30, or when the import needs over 5 more once it has the image. It stops and reaps the importer before it removes files or releases a lock; if the importer can't be killed, its files stay and it keeps the locks until it ends. The workstation ends an upload that has not moved for 10 minutes. No limit covers the wait for a backup before the upload, or cuts off a rollout after it.
   Once it holds the locks, the deploy settles any interrupted rollout, then refuses before the upload if its peak (three times the upload plus two database copies) would leave less than 10% of the disk free. The imported image is pinned, so Kubernetes' clean-up of unused images can't delete it before the switch.
2. Snapshot the live database with SQLite's online backup into `/var/lib/firecontroller/predeploy/`. Keep this rollback point and the newest other completed snapshot. Pruning leaves older copies without a completion marker alone.
3. Run `fcd migrate` from the new binary on a private copy of that snapshot and require a clean `quick_check`. This rehearses the exact migrations the daemon will run at startup, on real data, before anything live changes. On the same copy, [replay the retained review captures](review-replay.md) with the new binary and stop when it reads one worse than the deployed build did. Then [start the new release there once](hosting.md#trial-start) and use it, and stop if that fails.
4. Verify that the offsite-batch launch command selects an immutable old `fcd`, stage the candidate by source and digest, and provision the stable lease with read access for the existing phase-lock group. A missing lease on an installation with a selector requires reconciliation. During first conversion, initialize the selector to the verified old helper, install the static wrapper, and reload systemd. The batch must be inactive before the first conversion can complete. The installer leaves running units to finish normally. The wrapper preserves its existing arguments and substitutes the selected `fcd` path.
5. Record the exact pending deployment in the selector before draining and replacing the controller image with the [rollout helper](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/tools/deploy/kubernetes.py). The rollout process inherits the locks until it exits. Verify the deployment, running image digest, `/readyz` and served browser assets, then atomically activate the matching helper generation and clear the hold. The hold keeps the batch and pruning paused until the rollout is settled.

The trial follows every page of active projects. If the browser launches, it must finish its page report. A missing browser image is recorded as unavailable.

A failed or interrupted rollout is [settled from its record](hosting.md#interrupted-backup-restore-test-and-deploy-work), in the same run when possible and otherwise by the next deploy. The failure event reports `helper_state`: `settled` means the live release and its helper match and another deploy can start; `held` means the live controller needs attention first, and offsite backups stay paused. Use `--recover-crashloop` to deploy a fix over a crash-looping controller. `select-previous` requires a settled deployment. It takes the exclusive generation lease and then the phase lock, verifies the retained previous helper bytes, and atomically selects them for fresh batch processes. Coordinate that action with the matching application image. When migration changed the schema, restore the pre-deployment snapshot before starting the older image. Keep a reader from the creating generation for backups that require its schema or bundle format. A development deploy takes the newest `develop` commit that passed both push CI and the batch gate on this machine; container publication may still be pending. Investigate and repair CI failures. Before `develop` gets a release candidate, the deployer pushes its exact commit to a `claude/batch-test-*` branch and runs `make batch-gate` on the commit once that CI run is green. For an urgent live fix that can't wait for CI, `make batch-gate-local` runs `make check-predeploy`, `make build` and `make browser-smoke` on the deploy machine instead. Either way the gate records the exact commit in `~/.local/state/firecontroller/batch-gate.json`. `deploy.py` refuses when no recent commit passed both; a gate run on another machine doesn't count. `--recover-crashloop` needs CI but not the gate. For an urgent live fix, `--urgent "REASON"` deploys the pushed develop head without waiting for CI or the gate. It prints the checks that hadn't passed and records them with the reason in `~/.local/state/firecontroller/urgent-deploys.jsonl` on that machine. The full race suite runs in CI.

A matching database schema version does not prove that an older binary can read newer retained Hosted evidence. For pre-v1 recovery, keep the daemon, backup reader, and native `fc`/`fcmcp` clients matched to the retained state. A client that can display a final capture does not prove that an older daemon can publish a retained attempt, refresh its observer-owned publication, or rederive a completed comparison proof. If an accepted attempt is still unsettled, preserve its exact retained capture and use the matching runtime to recover it; do not repost the review or rewrite its evidence to fit an older reader.

Recovery identifies the rollout by its ID on the pod template and the running controller. Two deployments can share a source commit and an image. Before a crash-loop retry, keep the held rollout’s replay results separate from the new attempt. After returning to the prior template, restore its catalog even when both images use the same helper generation. If the candidate is live, verify its saved replay results against the digest recorded for that release and promote them before clearing the rollout hold.

Before upgrading from an S3-only restore proof, configure and test the Google destination under `operator-offsite-v1/google` in the host data directory. The installer requires `offsite.json` and the `state` directory there before replacing the proof unit. It does not create provider credentials.

`--require-idle` disables cooperative backup cancellation, refuses forced replacement on a drain timeout, and checks pending CLI and Hosted operations across all projects after closing admission. Choose a window that does not overlap the next scheduled backup. `--tmp-size-limit` changes only the existing disk-backed Controller `/tmp` EmptyDir. To move an installation from a mounted CodeRabbit executable to the private managed image, opt in with `--managed-coderabbit-cli` and supply the exact legacy volume name to `--detach-coderabbit-mount` with `--require-idle`. The preflight runs the baked executable before replacement. Set the local deploy setting `managed_coderabbit_cli` to retain that private image target in future develop rollouts. The public image is unchanged.

The installed wrappers, deployment and rollback all use the same local leases. Before first conversion, finish any manual helper or rollback invocation that still uses the old launch path. Use the installed commands for later generation changes so all participants share the same custody checks. Deployment retains the small private recovery files while a rollout might still reference them.

The focused source fixtures cover subprocess launch and rollback ordering, first-conversion refusal, and persistent recovery after an interrupted rollout. Installed qualification requires the effective systemd units, the packaged `fcd` running with its real arguments, and an isolated coordinated deployment and rollback.

### Review compatibility during recovery

Before the first write using a new retained format, verify the daemon, backup reader and clients that must consume it, including the runtime you would use for recovery. Record the exact source revision or image, the recovery point, and the supported forward step. Reconnect already-running CLI/MCP integrations with the matching build. Do not carry a pre-cutover executable forward merely because its database version stamp still matches.

For a release that changes a policy field or a required response field, also qualify the actual mixed-version client/server pairs you need to retain. Check that each supported CLI or MCP client can read the current policy and revision before replacing it, and that the job-list and job-detail reads still return their required fields. A successful read with the latest client does not prove the previous client can decode the response, and a successful daemon startup does not prove a rollback can read policies first written after cutover. If an exact pair is unqualified, use matching clients and keep the original recovery point rather than assuming that an optional field or an unchanged schema stamp makes the pair compatible.

Do not roll back past `166980010`. Earlier builds cannot read stopped Hosted attempts after the chat limit puts their reviews back in the queue.

#### Going back from reviews schema sixteen

Before any severity correction, use the stopped-service procedure below with [undo_finding_severity.sql](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/internal/reviews/testdata/undo_finding_severity.sql) and versions 16 and 15. Take the safety copy from the **latest** database, including evidence received after rollout. The script removes empty correction columns and restores the previous view. It refuses to erase corrections. After corrections exist, retain the latest database and run a forward fix or a rollback build that keeps the v16 review reader and writer. The v15 binary cannot read corrected route records. Never restore a pre-release snapshot over newer evidence.

#### Going back from credential labels schema two

To return to batch 40, stop the service and take a safety copy as in steps 1–3 below, substituting [undo_credential_dates.sql](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/internal/core/testdata/undo_credential_dates.sql) and `schema:credential_labels`. Version 1 needs no undo. For version 2, use the same exclusive lock and `sqlite3 -bail` procedure in step 4 with that script. This drops only the two dates and their recording trigger. All credentials, grants and labels remain. Check version 1 and `PRAGMA quick_check` before restarting the older image and matching helper. Keep the safety copy if the date history is needed.

#### Going back from reviews schema fifteen

Reviews schema fifteen stores each repeated pull summary once ([why](review-history-growth.md)). An older release refuses to open that database, so run [the undo script](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/internal/reviews/testdata/undo_pull_texts.sql) before starting one. It puts every summary back where it was, whether or not the old rows had finished moving, and keeps everything written since the upgrade. On a copy on the managed host, the safety copy took 42 s, the undo 6 s and the check 14 s. Prefer a forward fix if the service still works.

**The service must be stopped the whole time.** Hold the [deploy lock](hosting.md#one-command-deploy-and-its-settings) and make sure no backup is running. Then, on the server as root, with the server's own `sqlite3` (3.45; 3.37 is too old for step 3):

1. Copy `undo_pull_texts.sql` from this release to `/root/undo_pull_texts.sql`, and note the older release's image.
2. Stop the service: `kubectl -n firecontroller scale deployment/firecontroller --replicas=0`, then wait until `kubectl -n firecontroller get pods` no longer lists a `firecontroller` pod. The page pictures pod is separate and can stay.
3. In the same `bash` session, define a command that runs `sqlite3` as the service's own user, so that no file changes owner. That user can't enter `/var/lib/firecontroller`, so the command shows it the data folder as `/mnt`, for itself only:

   ```bash
   as_service() {
     unshare -m sh -c 'mount --bind /var/lib/firecontroller/data /mnt && cd / &&
       exec setpriv --reuid 65532 --regid 65532 --clear-groups sqlite3 "$@"' sh "$@"
   }
   as_service /mnt/firecontroller.sqlite "SELECT value FROM metadata WHERE key='schema:reviews'"
   ```

   If it answers `14`, skip to step 6. Stop on any value other than `14` or `15`. The script requires version `15` and cannot skip the [version 16 rollback](#going-back-from-reviews-schema-sixteen). For `15`, keep a copy with `as_service /mnt/firecontroller.sqlite "VACUUM INTO '/mnt/before-undo.sqlite'"`.
4. Run the undo. `flock` refuses if a daemon still has the database, and `-bail` leaves the database unchanged if any statement fails: `(flock -n 9 && as_service -bail /mnt/firecontroller.sqlite < /root/undo_pull_texts.sql) 9< /var/lib/firecontroller/data/daemon.lock`. It must exit with 0. When `flock` refuses, it prints nothing and exits with 1, and nothing has changed.
5. Check it with `as_service`, as in step 3: `SELECT value FROM metadata WHERE key='schema:reviews'` must answer `14`, and `PRAGMA quick_check` must answer `ok`.
6. Start the older release: `kubectl -n firecontroller set image deployment/firecontroller controller=OLDER_IMAGE`, then `kubectl -n firecontroller scale deployment/firecontroller --replicas=1`. Once `/readyz` answers 200, select its helper with `select-previous`. Delete `before-undo.sqlite` when the older release works.

If step 4 or 5 fails, don't start the older release. Set the replicas back to 1 to return to the newer one, which can open the unchanged database.

Backups made at schema fifteen still need a schema fifteen reader.

For changes to Hosted evidence, qualify each required path separately on a private retained copy:

- Read one final capture containing both a file finding and a pathless finding with each supported CLI and MCP build. Verify both findings are returned from the original capture. An operation status that says evidence is ready does not qualify the full evidence reader.
- Recover an admitted attempt before publication using its original operation and capture. An exact replay of an already-published attempt does not qualify first publication from an older retained capture. If the first publication refuses a retained timestamp or another retained field, preserve the original capture and matching recovery build for qualification rather than editing the evidence or starting a replacement review.
- Refresh the publication already owned by an external observer, where applicable, without treating a stored display as a successful refresh.
- Re-derive the completed comparison proof after settlement. A successful recovery of an unpublished attempt does not prove this read.

A missing or unsupported step is a compatibility limit, not an instruction to post a replacement review, replay the provider action or regenerate historical evidence. After the cutover writes, recovery without losing those writes needs a runtime that reads the newer state. Using the preserved pre-cutover recovery point with the predecessor is a separate recovery choice; it cannot carry those writes forward.

## Versioned installation payload

Use [the generation packager](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/tools/install/generation_package.py) to stage one Linux/amd64 payload containing the image's exact `fcd`, the qualified rclone binary, and the deployment helper archive from the same Git revision. Supply a locally loaded image digest and independently verified executable hashes. The packager verifies the image's source label and extracts `fcd` from an immutable, never-started local container. The package records the OCI image reference so the image can be retrieved separately by digest. Service configuration, credentials, database files and backups stay outside the payload. Assemble the package at a fresh file path under a canonical directory owned by the invoking user, with no group or other access (for example, mode `0700`).

```sh
python3 tools/install/generation_package.py assemble --repository . \
  --source "$RELEASE_SOURCE" --image "$RELEASE_IMAGE" \
  --fcd-sha256 "$RELEASE_FCD_SHA256" \
  --rclone "$RELEASE_RCLONE" --rclone-sha256 "$RELEASE_RCLONE_SHA256" \
  --output "$RELEASE_PACKAGE"
python3 tools/install/generation_package.py verify --package "$RELEASE_PACKAGE" \
  --package-sha256 "$RELEASE_PACKAGE_SHA256" --source "$RELEASE_SOURCE" --image "$RELEASE_IMAGE"
```

Keep the package digest with the release receipt and supply that digest on the receiving host. Verification checks the exact inventory, hashes, executable architecture and nested helper archive. Use `materialize` with the same arguments and `--output` pointing to a new directory under an owner-private parent to make the verified executables and deployment helpers available for preflight. The staged rclone copy is available for recovery. The installed backup jobs continue to use their configured transport and credentials. Installation and activation require the deployment and backup checks above.

## Published artifacts

The [CI workflow](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/.github/workflows/ci.yml) runs on pull requests and pushes to `develop` and `main`. Its container job builds the Linux/amd64 image once and checks that actual image. After the required check families succeed, a separate job publishes that same saved image to `ghcr.io/firecontroller-firedevops/firecontroller:sha-COMMIT`, where `COMMIT` is the full source revision. It does not rebuild after testing. A pushed image also carries the [client bundles](client-updates.md) built from its source. Publication pulls the pushed tag back and selects its registry-qualified digest; a local Docker alias cannot become a deployment reference. Repository/source labels and the workflow's image-reference artifact bind the source commit to the registry digest. `develop` images are temporary development candidates; publishing from `main` does not create a versioned stable release.

A newer branch push supersedes earlier push CI for that branch. See the [CI scheduling contract](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/tools/ci/scheduling.md) for supersession and the publication lock. Only pushes to the selected branches publish; pull requests have no registry write permission. The current unprotected `develop` publisher is a temporary pre-v1 arrangement for this installation. Before official releases, publication must be restricted to protected `main` and its workflow/artifact trust boundary reviewed; an unprotected development branch is not a trusted release source. The publication job uses its short-lived `GITHUB_TOKEN`, with package write permission limited to that job; no personal registry token or deployment credential is required. The first package is private by GitHub's default. Set its visibility to public in the package settings to permit anonymous pulls; this is independent of the source repository's visibility. The image contains no operator catalog, credentials, provider CLI or live data. Those remain private runtime mounts under the [container contract](container-runtime.md).

A `develop` push with [full proof on the same batch commit](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/tools/ci/README.md#batch-commits-on-develop) can reuse the candidate’s checks. It still builds and tests its own image when publishing.

Without that proof, development website-only pushes can reuse backend qualification from the latest successful `develop` push run. The selector compares that run's exact source with the candidate. Only `webapp/`, embedded browser assets and the browser-experience documentation may differ. Source/browser checks, packaged qualification, the container check and the full race suite run. Windows/macOS native smoke is skipped for that selection. Qualified documentation-only changes still run source/browser and documentation checks, skip packaged qualification, the container check and native smoke, and publish no image or client bundle. Reuse the artifacts of the last full run. Documentation-only `develop` pushes and PRs into `main` still run all twelve race shards. See [Go race scope](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/tools/ci/README.md#go-race-scope) for other PRs and fallback behavior.

The publication summary and `image-reference-COMMIT` artifact contain the full `ghcr.io/...@sha256:...` deployment reference. Use that digest, rather than selecting whichever commit happens to be current later. Revision tags are the lookup convenience; the digest identifies immutable image contents. Image publication does not restart a running installation.

## Native client bundles

Successful Linux qualification and Windows/macOS smoke jobs retain the binaries they tested as `clients-*` workflow artifacts for fourteen days. `develop` pushes skip the macOS smoke, so their runs carry no macOS bundle; take macOS bundles from a `main` push or a PR into `main`. Each bundle contains `fc`, `fcd`, `fcmcp`, matching public docs/skills, a source/platform/binary-hash manifest and an archive checksum. The packaging helper refuses binaries without the exact clean source revision. Choose artifacts from a fully successful CI run for the intended commit; an artifact from an otherwise failed run is not a qualified release. Workflow artifacts are development downloads, not a permanent public release catalog.

Download an artifact through its Actions run page or `gh run download RUN_ID --repo FireController-FireDevOps/FireController --name ARTIFACT_NAME`. Verify the adjacent `.sha256` before extracting the archive. Keep each revision's binaries and guidance together. Refresh any already installed FireController skill directories from that same bundle, including their referenced files; replacing binaries alone leaves agents with stale procedures. Preserve unrelated host metadata and locally added resources. Updating a generated launcher affects future processes; an already-running MCP session needs its normal host reconnect, preserving the same private profile. [Client updates](client-updates.md) can keep an installed machine on the service's release.

For a local native bundle build, the archive is the completion marker, not the `.sha256` file on its own. An interrupted build can leave only the checksum; the packager will not overwrite it. Retry in a fresh output directory and verify both files before use.

Bundle generation routes skill links to private `references/docs/` copies of that exact release's canonical documentation, including links within supporting references. Install or update all bundled FireController skill directories by merging their complete contents, creating the package-owned generated documentation while preserving host metadata and custom files; do not copy only `SKILL.md` or create a shared global docs directory. The two operational skills link to each other locally. Links from those skills to optional onboarding and application source use the release revision. Generated documentation is not maintained separately from `docs/`.

### Install local skills

Prefer the [skills plugin](plugin.md), which installs and updates these skills for Claude Code and Codex. Install them by hand only for a host without plugin support.

Install `firecontroller-use` and `firecontroller-reviews` as sibling directories from one verified bundle. The bundle also ships `firecontroller-onboard` for installation and connection setup. Use the intended client's scope and environment.

| Client | User scope | Repository scope |
| --- | --- | --- |
| Claude Code | `~/.claude/skills/` | `.claude/skills/` |
| Codex | `~/.agents/skills/` | `.agents/skills/` |

[Claude Code skill locations](https://code.claude.com/docs/en/skills#where-skills-live) and [Codex skill locations](https://learn.chatgpt.com/docs/build-skills#where-codex-loads-local-skills) describe discovery and scope precedence.

Use the repository's [client bundle tool](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/tools/release/package-clients.py) against the archive and exact source revision. The default invocation checks the source, archive hash, and selected destinations before showing the plan. Add `--apply` to write the files. Select `claude-code` or `codex` and pass the intended user home or repository root explicitly. Select `codex-legacy` only for an existing client whose configured skill root is `.codex/skills`, including Windows installations using that root.

```sh
python3 tools/release/package-clients.py install-skills \
  --archive "$CLIENT_ARCHIVE" --sha256 "$CLIENT_ARCHIVE_SHA256" \
  --source "$RELEASE_SOURCE" --client codex --scope-root "$HOME"
```

The ordinary install merges package files into the two selected skill directories and preserves other files, including local resources and host metadata. It refuses conflicting links or file types, a manifest identifying another skill, and a conflicting package path without a matching installed skill manifest. It leaves onboarding and other skills alone.

For managed releases, independently verify the staged immutable client generation against the exact release archive, its checksum and source revision, and every expected packaged skill file before switching the existing `current` pointer. Keep the previous verified generation available. Existing links follow the pointer immediately: neither plan nor apply with `--managed-current` is a preactivation verification, because both check the generation already selected by that pointer. After the independent staged verification succeeds, activate the generation and pass the `current` path with `--managed-current` to verify the selected generation against the bundle and install links to its two skill directories. Existing links to the same `current` path are kept. A link pointing directly at a sibling immutable release is replaced only when its source manifest identifies that generation. The installer refuses other links and occupied directories. These operations leave the generation directories and pointer intact. Creating a link requires the local host to already permit it.

Apply only to a user home or repository scope whose destination directories and ancestors are under trusted control and cannot be changed by untrusted accounts during installation. If you cannot ensure that, use a private scope or leave the operation in plan mode. The installer checks paths but does not provide isolation from concurrent directory changes. For managed links, this requirement also applies to the `current` pointer, the selected generation, and their ancestors for as long as any installed link can reach them. Keep those paths and all files in each linked generation under trusted custody. Installation verifies the selected package contents at that time; it does not continuously reverify those files or prevent later edits. If lifetime custody cannot be maintained, do not use managed links.

In default copy mode, apply replaces checked files individually, not as one bundle. Apply only one verified bundle at a time to a given scope. If apply stops partway through, stop consuming guidance from that scope until a complete apply of the intended verified bundle succeeds without another writer.

A successful copy-mode apply updates only the files in the incoming bundle. It does not remove companion files retired by a newer release, because they cannot be distinguished from host-local resources. If retired guidance must not remain readable, use a fresh trusted scope. Do not delete files from an existing scope on the basis of absence from the new bundle alone.

Managed installation updates each eligible skill link separately, so for a moment the set can be mixed. Stop agents that use guidance in that scope before apply, and start them again once both operational skill links resolve to the intended generation. If apply stops partway through, retain the previous verified generation, verify that `current` selects the intended revision, and rerun the same install before retiring the previous generation. If live-path verification rejects the selected generation, stop using the linked guidance and restore the previous verified pointer before further attempts. Do not force the remaining links or expose an unverified replacement generation.

Check other enabled skill scopes for duplicate FireController names, including `.agents/skills` and `.codex/skills` on a Codex installation. Select the root the intended session actually loads. Preserve any custom resources before retiring a confirmed superseded entry. Host-specific instructions can refer to the skills by name.

After refreshing skills, compare both resolved `SKILL.md` files with the extracted bundle and check that the linked references are available within the installed skills. Start fresh sessions for skill discovery and reconnect MCP with the same bound connection. Confirm that each skill is available from the intended path, then use `context` to verify a local adapter's actual source revision and `doctor` to verify its bound worker. A safe assigned-job read checks that the refreshed host can use the MCP tools. Record host behavior separately from file checks and SDK handshake results.

A managed installation can keep bound launchers on a stable absolute executable path and atomically move that path to a verified package. This lets future processes select the installed build together and lets existing capable MCP processes report a [launch-target mismatch](agent-client.md#profiles-and-identity) without changing their authenticated binding. Retain executable files needed by running processes. A client-only output or guidance change does not require redeploying an otherwise unchanged daemon.

## Deployment boundary

For the published-artifact path, pull the published digest on the target host and select it in the existing deployment. For a local Docker installation, use the [container guide](container-runtime.md); an existing Kubernetes installation updates its controller image by digest while preserving its private volumes, runtime bindings and single-writer replacement strategy. The daemon and embedded browser ship together.

After an upgrade, reload a browser tab that was open before the rollout if a project view reports an invalid response. The tab may still be running the previous validator even though the daemon already serves the new bundle. For job reads from the CLI or MCP, use the client bundle matching the deployed daemon revision and reconnect any still-running MCP process. Omitted job preview and detail fields from older daemons are not supported by the current strict job readers.

### Same-user trust scope

The deployment helpers under `tools/deploy` trust the installation operator account they run as. A process running as that account, or as root, can already replace the image, the helpers and the database, so changing a file or directory entry in place while a helper runs is outside the helpers' protection. The helpers check identities, digests and leases to catch mistakes, interruptions and other accounts, not to defend against that operator. Review findings that only describe a same-user or root process editing, replacing or relinking operation files mid-run are declined with this section as the reason. Findings about other accounts, provider workers, interruptions, crashes and I/O errors stay in scope.

## Bounded Kubernetes rollout

The operator [deployment helper](https://github.com/FireController-FireDevOps/FireController/blob/3b9ce41cfdd9d0be8dc91cd4e492898603b55e94/tools/deploy/kubernetes.py) takes an already published image digest, the existing service origin/instance and a protected global-administrator credential file. It requires a single-replica deployment that uses `Recreate` or the [zero-gap handover](hosting.md#zero-gap-handover) rolling strategy, checks the instance and drain capability, then pulls and starts the candidate on the current node in a disposable pod with no live data or credential mounts. A pull/startup failure therefore precedes any drain. The pod is removed afterward. Image contents remain the published artifact; there is no binary copying or rebuild on the server.

The service's global-administrator-only `POST /api/v1/operator/deployment-drain` with `{}` stops **new native dispatch**, atomically with entry to the supervised work section. `GET` returns process-local `draining` and `active_dispatches`; `DELETE` explicitly abandons the drain. A drain ends by itself 10 minutes after the last `POST` or `GET`, so a killed deploy can't keep reviews paused; the helper's own polling renews it. Merges and auto-merge changes are never refused: the drain counts one already under way as active, and the switch lets a running request finish. Its durable reservation makes a retry check GitHub instead of merging twice. Repeated begin/cancel calls are idempotent. The state is reset by a new daemon process, not stored as project policy. Queued requests, jobs, messages, grants, taper and remote Hosted observations continue to exist; ordinary API and website use remain available. Workers do not need a new flag or review-control change. Operation/queued-receipt responses carry the current `X-FC-Deployment-Draining` response header; matching CLI/MCP clients explain the queued wait without changing stored state or requiring an operator-status read. Older clients keep their existing JSON shape.

The helper waits up to **600 seconds by default**, proceeding as soon as local preparation/dispatch/retention finishes. `--drain-seconds` allows an explicit zero-through-3600-second override. Queued requests and externally running Hosted reviews do not extend the wait. At the deadline it replaces the controller using normal graceful termination, with a ninety-second Kubernetes termination grace. Native worker shutdown allows forty seconds for the existing bounded capture retention/publication path. A changed deployment resource version refuses the replacement instead of overwriting another operator's edits. An abandoned pre-replacement attempt cancels the drain; once replacement may have been submitted, an unknown outcome requires inspecting that same deployment rather than reopening old admission blindly.

CLI output is buffered while the child runs. On normal cancellation, the bounded capture is saved using a cancellation-independent retention budget; the recovery worker verifies retained files and settles the original attempt without rerunning a provider review. Partial captures cannot become complete or clean reviews. A hard kill before saving can lose buffered output; restart retains possible execution as uncertain. The rollout reports whether it reached its drain deadline. The [execution owner](review-execution.md) and [provider recovery owner](provider-resumption.md) define result recovery. An independent executor that survives container replacement is outside this rollout mechanism.

Run the helper from an operator host with Kubernetes access and the private administrator file, for example:

```sh
python3 tools/deploy/kubernetes.py \
  --image ghcr.io/firecontroller-firedevops/firecontroller@sha256:REPLACE_WITH_PUBLISHED_DIGEST \
  --source-revision FULL_SOURCE_COMMIT \
  --url https://controller.example.com \
  --instance-id INSTANCE_ID \
  --credential-file /private/controller-admin.token
```

Installation-specific namespaces, deployment/container names, Kubernetes context and command prefix are optional arguments. The helper does not install credentials or grant access. It refuses servers without the drain endpoint; bootstrap to a drain-capable revision is a one-time operator transition, not a permanent compatibility path. Successful rollout checks the selected image, original instance and reopened admission, allowing a thirty-second read-only verification window for transient gateway/readiness errors after Kubernetes becomes ready. This rechecks health and never repeats replacement or mutating requests; retained-data upgrades still require the independent [backup and restore checks](backups.md).
