# Restoring an old backup

A release only inspects and restores a backup with its own database layout, and never upgrades one on the way ([why](backups.md)). A backup from before an upgrade that changed the layout therefore needs the release that wrote it. This guide finds that release, restores with it, then moves the copy forward. Work in a private directory on a machine other than the live server. If the server itself is gone, start with [rebuilding after a lost server](rebuild-lost-server.md).

## 1. Find the release

Run `fcd backup-fetch` ([offsite](offsite-backups.md#operator-commands)) or `fcd backup-inspect` with any release that has [this record](backups.md#which-release-wrote-a-backup). Neither needs the old server.

| What it says | What to do |
| --- | --- |
| It succeeds | Restore with the release you are running. `written_by` names the writer, or says `unknown`. |
| `Restore it with the release that wrote it, COMMIT.` | Continue with [step 2](#2-build-it) and that commit. |
| `A modified build of COMMIT wrote it` | Try that commit. Restore only if its `backup-inspect` accepts the backup. |
| `Version unknown: …`, with a release that last served the database | Try that release first, but it may not be the writer. Restore only if its `backup-inspect` accepts the backup. |
| `Version unknown: …`, without one | Use the versions in the message, as below. |

Backups from before releases recorded any commit are refused with the differing layout versions only. Use the listed release for the matching row. Version numbers alone cannot establish compatibility. Two builds can expect different table definitions under the same stamp. Keep the original archive untouched. Before using any other build, run its `fcd backup-inspect` on a private copy and confirm that both the versions and the [physical catalog](backups.md) pass validation.

The version numbers below come from `baselineDomainVersions` in each listed commit's `internal/core/schema_baseline.go`. They narrow the search for a compatible build. Check the full map and inspect the backup before restoring.

| `inbox` | `instance_health` | `managed_backup_publications` | `review_execution_indexes` | Release |
| --- | --- | --- | --- | --- |
| 9 | 8 | 1 | 6 | `4fbd1de08` |
| 9 | 9 | 1 | 6 | `97c032a87` |
| 9 | 9 | 2 | 7 | `0e200c248` |
| 9 | 9 | 2 | 8 | `24047d769` |

For anything else, list the commits that changed a version and read the map in each:

```sh
git log --first-parent --format='%h %cI %s' -G'^[[:space:]]"[a-z_]+": +[0-9]+,' develop -- internal/core/schema_baseline.go
git show COMMIT:internal/core/schema_baseline.go | grep -A80 'baselineDomainVersions = map'
```

## 2. Build it

The server keeps only the last few releases, under `operator-offsite-v1/releases/COMMIT/fcd`. Build any other from Git with the Go version in its `go.mod`. If your clone doesn't have the commit, run `git fetch origin COMMIT` first, with all 40 characters:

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
/private/fcd-COMMIT restore --bundle /private/fetched/BACKUP_ID --data-dir /private/restored --timeout 45m
```

Allow more than the default five minutes for a large copy. The restored copy is inactive. To only read old data, stop here and open its database read-only.

## 4. Move it forward

**Stop after step 3** for Health v6 or any sealed historical backup that current tooling rejects for an older execution schema or an unsupported physical definition with the same version stamp. Keep the original unchanged and the inactive copy fenced and disconnected. Neither matching-build verification nor acceptance by an intermediate release qualifies that copy for conversion or live recovery.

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

For any other gap, if `migrate` refuses with `schema_unsupported`, build the last release before the refused domain's step was removed, migrate with that one first, then try the current release again. `git log -S'STEP_NAME' -- internal/` finds where a step was removed. Keep an untouched copy of the restored directory before each step.
