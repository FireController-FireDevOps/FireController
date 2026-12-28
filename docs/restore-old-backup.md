# Restoring an old backup

A release only inspects and restores a backup with its own database layout, and never upgrades one on the way ([why](backups.md)). A backup from before an upgrade that changed the layout therefore needs the release that wrote it. This guide finds that release, restores with it, then moves the copy forward. Work in a private directory on a machine other than the live server. If the server itself is gone, start with [rebuilding after a lost server](rebuild-lost-server.md).

## 1. Find the release

Run `fcd backup-fetch` ([offsite](offsite-backups.md#operator-commands)) or `fcd backup-inspect` with any release. If the layouts differ it refuses the backup and names the commit that wrote the backup, for example `Restore it with the release that wrote it, 24047d769….`

Backups made before releases recorded their commit are refused with the differing layout versions only. Use the listed release for the matching row. Version numbers alone cannot establish compatibility. Two builds can expect different table definitions under the same stamp. Keep the original archive untouched. Before using any other build, run its `fcd backup-inspect` on a private copy and confirm that both the versions and the [physical catalog](backups.md) pass validation.

| Backup taken (UTC, 2026)         | `inbox` | `instance_health` | `managed_backup_publications` | `review_execution_indexes` | Release     |
| -------------------------------- | ------- | ----------------- | ----------------------------- | -------------------------- | ----------- |
| 20 Dec 15:49 to 21 Dec 11:41     | 9       | 8                 | 1                             | 6                          | `4fbd1de08` |
| 21 Dec 13:08 to 21 Dec 22:39     | 9       | 9                 | 1                             | 6                          | `97c032a87` |
| 21 Dec 23:25 to 22 Dec 01:55     | 9       | 9                 | 2                             | 7                          | `0e200c248` |
| 22 Dec 02:18 to the next upgrade | 9       | 9                 | 2                             | 8                          | `24047d769` |

For anything else, list the commits that changed a version and read the map in each:

```sh
git log --first-parent --format='%h %cI %s' -G'^[[:space:]]"[a-z_]+": +[0-9]+,' develop -- internal/core/schema_baseline.go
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
/private/fcd-COMMIT restore --bundle /private/fetched/BACKUP_ID --data-dir /private/restored --timeout 45m
```

The default five minutes is too short for a full copy: restoring one of 3 GB took eight on 22 December 2026. The restored copy is inactive. To only read old data, stop here and open its database read-only.

## 4. Move it forward

A copy must be [activated](backups.md) with its own release before any release will upgrade it. Activation records that the old server is fenced, so do it only on a private copy or in a real recovery.

```sh
/private/fcd-COMMIT restore-activate --data-dir /private/restored --expect-instance NEW_INSTANCE --fenced-predecessor SOURCE_INSTANCE --admin-token-file /private/new-admin-token --timeout 45m
/private/fcd-CURRENT migrate --data-dir /private/restored --timeout 30m --validate-source
```

Each release carries only recent upgrade steps. For every backup in the table above, and any later one up to `7e8ff340c`, go through `7e8ff340c`, which has all the steps they need. The current release refuses the copy until then, and changes nothing in it.

```sh
/private/fcd-7e8ff340c migrate --data-dir /private/restored --timeout 30m --validate-source
```

Then run the `migrate` above again with the current release. On 24 December 2026 this brought the oldest backup still kept, from 20 December, up to date with every check passing. The upgrade itself took under a second.

For any other gap, if `migrate` refuses with `schema_unsupported`, build the last release before the refused domain's step was removed, migrate with that one first, then try the current release again. `git log -S'STEP_NAME' -- internal/` finds where a step was removed. Keep an untouched copy of the restored directory before each step.
