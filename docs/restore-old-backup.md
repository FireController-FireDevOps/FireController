# Restoring an old backup

A release only inspects and restores a backup with its own database layout, and never upgrades one on the way ([why](backups.md)). A backup from before an upgrade that changed the layout therefore needs the release that wrote it. This guide finds that release, restores with it, then moves the copy forward. Work in a private directory on a machine other than the live server. If the server itself is gone, start with [rebuilding after a lost server](rebuild-lost-server.md).

**Health v6 hold:** For a sealed backup with `instance_health` version 6, use only an independently verified matching backup-capable build for offline inspection and, if needed, an inactive copy. Follow the [historical backup restriction](backups.md#operator-commands); keep the archive unchanged and any copy fenced and disconnected. Stop after step 3. Do not start, activate or migrate that copy, even with its exact writer build.

## 1. Find the release

A reader can refuse an otherwise intact backup from an incompatible release. The current `backup-fetch` and `backup-inspect` do not identify its writer commit or report its domain versions on that refusal. A failed cloud fetch can report `offsite_archive_invalid` and attempts to remove its newly created destination on failure; that error alone does not prove a layout mismatch. Do not inspect or restore from a failed fetch, even if cleanup left files behind.

Keep the original cloud objects or local archive untouched. For a cloud recovery, select the exact backup ID rather than retrying a movable latest pointer. The private cloud receipt records the backup ID and `snapshot_finished_at`, but not the source commit or domain versions. Read the selected `receipt.json` using the configured rclone remote, or read the `latest.json` pointer once to identify the candidate ID:

```sh
rclone --config /private/rclone.conf cat REMOTE_AND_FOLDER/OLD_INSTANCE/latest.json
rclone --config /private/rclone.conf cat REMOTE_AND_FOLDER/OLD_INSTANCE/BACKUP_ID/receipt.json
```

Substitute the remote and folder from `offsite.json`, the source instance and the selected ID. Treat the receipt as a selection hint only; the official fetch below independently verifies the exact receipt and archive. Stop on a missing, malformed or conflicting receipt. Keep the configuration and receipts private.

Use a trusted deployment or release record for the selected snapshot's time to identify a candidate source commit. For example, a contemporaneous saved Kubernetes Deployment records `firecontroller.dev/source-commit`; a kit captured later does not establish the writer of an older snapshot. The table below is a candidate list if a trusted historical record gives the layout versions. Version numbers alone cannot establish compatibility: two builds can expect different table definitions under the same stamp.

If you have a plausible candidate release, build it in step 2, then use its `backup-fetch --id BACKUP_ID` into a fresh private destination and its `backup-inspect` in step 3. Only successful verification by that exact build proves it can read the backup. If you have a local bundle, use the same build's `backup-inspect` instead of fetching it. If the reader refuses, preserve the original and do not adopt the failed destination or rewrite version markers. If only a cloud backup remains and no trustworthy candidate can be found, the current tools have no reliable cloud-only writer-identification procedure. Stop and obtain the matching release from the installation owner; do not assume that an arbitrary older build or a failed fetch is a verified recovery point.

The version numbers below come from `baselineDomainVersions` in each listed commit's `internal/core/schema_baseline.go`. They narrow the search for a compatible build. Check the full map and inspect the backup before restoring.

| `inbox` | `instance_health` | `managed_backup_publications` | `review_execution_indexes` | Release |
| --- | --- | --- | --- | --- |
| 9 | 8 | 1 | 6 | `4fbd1de08` |
| 9 | 9 | 1 | 6 | `97c032a87` |
| 9 | 9 | 2 | 7 | `0e200c248` |
| 9 | 9 | 2 | 8 | `24047d769` |

For any other known layout, list the commits that changed a version and read the map in each. Replace `CURRENT` with the intended current release's full source commit or ref:

```sh
git log --first-parent --format='%h %cI %s' -G'^[[:space:]]"[a-z_]+": +[0-9]+,' CURRENT -- internal/core/schema_baseline.go
git show COMMIT:internal/core/schema_baseline.go | grep -A80 'baselineDomainVersions = map'
```

## 2. Build it

The server keeps only the last few releases, under `operator-offsite-v1/releases/COMMIT/fcd`. Build any other from Git with the Go version in its `go.mod`:

```sh
git worktree add --detach ../fc-COMMIT COMMIT
cd ../fc-COMMIT
npm --prefix webapp ci --ignore-scripts --no-audit --no-fund && npm --prefix webapp run build
go build -o /private/fcd-COMMIT ./cmd/fcd
```

The two `npm` steps build the website. Skip them if you only need to restore: the rest of `fcd` works without it.

## 3. Restore

```sh
/private/fcd-COMMIT backup-fetch --config /private/offsite.json --id BACKUP_ID --destination /private/fetched
/private/fcd-COMMIT backup-inspect --bundle /private/fetched/BACKUP_ID --timeout 45m
/private/fcd-COMMIT restore --bundle /private/fetched/BACKUP_ID --data-dir /private/restored --timeout 45m
```

Allow more than the default five minutes for a large copy. The restored copy is inactive. To only read old data, stop here and open its database read-only.

## 4. Move it forward

**Stop after step 3** for Health v6 or any [sealed historical backup](backups.md#operator-commands) that current tooling rejects for an older execution schema or an unsupported physical definition with the same version stamp. Keep the original unchanged and the inactive copy fenced and disconnected. Neither matching-build verification nor acceptance by an intermediate release qualifies that copy for conversion or live recovery.

Continue only with a recovery point qualified for activation and migration.

A copy must be [activated](backups.md) with its own release before any release will upgrade it. For recovery, [stop and fence the old server](rebuild-lost-server.md#1-stop-the-old-server) before activation. The command records that you have done this. A private directory alone provides no isolation. For a rehearsal, run activation and migration only inside the [verified networkless sandbox](rebuild-lost-server.md#rehearsing) and discard the copy afterwards.

Use a new admin token for the restored copy. If you already generated one for this recovery, reuse its private file and skip the next command. Otherwise, in an owner-only directory, create it once without overwriting an existing file. Stop if generation fails.

```sh
(umask 077 && set -C && openssl rand -hex 32 > /private/new-admin-token)
```

Use the same token file for activation and the later client checks. Substitute its actual path below.

```sh
/private/fcd-COMMIT restore-activate --data-dir /private/restored --expect-instance NEW_INSTANCE --fenced-predecessor SOURCE_INSTANCE --admin-token-file /private/new-admin-token --timeout 45m
/private/fcd-CURRENT migrate --data-dir /private/restored --timeout 30m --validate-source
```

Each release carries only recent upgrade steps. For eligible backups from the builds listed above, try `7e8ff340c` as an intermediate release. Confirm that it accepts the full source layout before continuing.

```sh
/private/fcd-7e8ff340c migrate --data-dir /private/restored --timeout 30m --validate-source
```

Then run the `migrate` above again with the current release.

For any other gap, if `migrate` refuses with `schema_unsupported`, build the last release before the refused domain's step was removed, migrate with that one first, then try the current release again. `git log -S'STEP_NAME' CURRENT -- internal/` finds where a step was removed; substitute the intended current release's full source commit or ref, since step 2 leaves you on the older detached worktree. Keep an untouched copy of the restored directory before each step.
