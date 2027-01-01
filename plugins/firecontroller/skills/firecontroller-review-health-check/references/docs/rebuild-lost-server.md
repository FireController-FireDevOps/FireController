# Rebuilding after a lost server

**In short:** with one of the cloud accounts that hold the backups, FireController can be rebuilt on another machine. The key that opens the backups is stored beside them. The records come back in about 15 minutes. Putting the web address, keys and logins back takes longer; a server kit makes that quicker.

Practised on 23 December 2026 on a workstation, from the OneDrive copy, up to and including step 5. Steps 6 to 8 have not been practised. [What the practice showed](#what-the-practice-showed) has the times.

## What you need, kept away from the server

| Item | Holds | Without it |
| --- | --- | --- |
| Offsite backup | the database and review captures, up to about three hours old | nothing can be rebuilt |
| Sign-in to one cloud account | the backups and, in the `how-to-restore` folder beside them, [their key, a note and the set-up files without secrets](offsite-backups.md#the-key-beside-the-backups) | use another destination |
| Server kit | the Kubernetes objects, proxy settings, GitHub App key, webhook secret, review catalog, provider logins, systemd units and host settings under `/etc/firecontroller` | each has to be made again by hand ([step 6](#6-put-the-set-up-back)) |

Keep the kit in an owner-private folder on the operator's machine. If it is lost together with the server, the records still come back, the set-up files are in the cloud folder, and the logins can be made again.

Make a new kit after changing anything in that list:

```sh
python3 tools/recovery/server_kit.py
```

It uses the [deploy settings](hosting.md#one-command-deploy-and-its-settings), reads the server over SSH, changes nothing there, and writes `~/.config/firecontroller/recovery/server-kit-DATE.tar.gz`. Check the skipped list before relying on the kit. If the collector could not list the data root or systemd directory, restore access and collect the kit again. The 64 MiB private-file collection limit includes file and directory tar metadata, padded file payloads and the manifest, even for empty files, links and skipped paths. Kubernetes object exports are separate. If the limit is exceeded, no kit is saved. For offsite credentials, the collector follows the saved standard `/etc/firecontroller/offsite.json`, `batch.json` and `offsite-batch.json` settings and explicit destination JSON files in that same directory to the default `/var/lib/firecontroller-offsite/rclone.conf` or named `.conf` files directly in its private `rclone-configs` directory. It reports unavailable, linked or unsupported dependencies instead of walking other credential directories. Save any custom configuration or credential paths separately in private custody. The archive holds secrets.

Use a private output directory that you own, with no symbolic links in its path. The helper reads the entire compressed archive back from the open file before publishing it in that directory. It never replaces an existing kit. On Linux, publication uses the open file through `/proc/self/fd`.

Mounting the offsite store or one of its subdirectories does not add it to the kit. The collector saves only the private configuration files selected by the documented settings above. It skips files with hardlinks outside the selected settings. For hardlinks within those settings it reads the references from the saved target. If a link changes while the archive is recording its metadata, collection stops and you must start again. It skips broader mounts that would also include that store. Check the list of skipped paths for any other setup files you need to save separately.

Keep the host settings directory separate from the server data root. The kit refuses to start if either directory contains the other, including through an alias. It excludes live records, managed backups, deployment snapshots (`predeploy`) and migration rehearsals (`predeploy-work`) from setup collection, including mounted subdirectories. Check `kit.json` for omitted paths, including unsupported entries such as sockets and named pipes. Recreate these through their owning services.

## Rehearsing

Never let a practice copy reach the outside. [Activation](backups.md#operator-commands) and [release](provider-resumption.md) record that the old server is stopped, which is untrue in a practice, so the copy must have no way to act. Run steps 3 to 5 in a sandbox without a network that shows only the drill folder, for example:

```sh
bwrap --unshare-all --die-with-parent --clearenv --ro-bind /usr /usr --symlink usr/bin /bin --symlink usr/lib /lib --symlink usr/lib64 /lib64 \
  --proc /proc --dev /dev --tmpfs /tmp --bind /private/drill/data /data --ro-bind /private/drill/bin /app COMMAND
```

Before starting anything, prove it from inside: only the `lo` interface exists, and connecting to GitHub fails. Clients that check the copy have to run inside too. Give the daemon no token, catalog, push or remote MCP options. Delete the folder afterwards.

## 1. Stop the old server

In a real loss, make sure the old server can't come back and act beside the new one: delete it, or cut its network and revoke its GitHub App key. Two running instances can both post reviews.

## 2. Get the programs

Clone the repository, then build [`fcd` and `fc`](development.md#build-and-checks) from the newest `develop`:

```sh
npm --prefix webapp ci --ignore-scripts --no-audit --no-fund
make build
python3 -I tools/install/qualified_rclone.py /private/rclone
```

Without the browser build, `fcd` works but its website answers 503.

## 3. Fetch and restore

Follow `how-to-restore/HOW-TO-RESTORE.txt` in the cloud folder. It gives the connection settings and a ready `offsite.json` for that destination. If the note is missing, write `/private/offsite.json` from the [example](https://github.com/FireController-FireDevOps/FireController/blob/966cf37673514022e5bd8098c640f621c4f96452/examples/offsite/offsite.json):

- Set `rclone_binary` to `/private/rclone` and `rclone_config` to `/private/rclone.conf`. Recreate the provider login and matching crypt configuration in that private file using the saved backup key and the provider account. Keep both the file and its directory private.
- Set `instance_id` to the old instance. List it with `/private/rclone --config /private/rclone.conf lsf REMOTE:`, using the encrypted remote and folder.
- `remote`: the encrypted remote and folder that contain that instance's folder.
- `state_dir`: a new private folder. `source_root` can name a folder that doesn't exist.
- `timeout`: `60m`. `max_bundle_bytes`: well above the unpacked backup, which was 3.1 GB in December 2026.

```sh
fcd backup-fetch --config /private/offsite.json --destination /private/fetched
fcd restore --bundle /private/fetched/BACKUP_ID --data-dir /private/data --timeout 45m
```

If `fcd` refuses the backup's layout, it names the release that wrote it, or says why it can't tell: follow [restoring an old backup](restore-old-backup.md). `restore` prints the new `instance_id`. Allow free space for about three times the unpacked backup.

## 4. Activate

Create a new admin token once, in an owner-only directory. If you already created it for this recovery, skip this command and reuse the same file. Stop if generation fails.

```sh
(umask 077 && set -C && openssl rand -hex 32 > /private/admin-token)
```

If activation loses its response, retry with the same instance IDs and the same token file. Never regenerate the token on a retry. Migrate only after activation succeeds.

```sh
fcd restore-activate --data-dir /private/data --expect-instance NEW_INSTANCE --fenced-predecessor OLD_INSTANCE --admin-token-file /private/admin-token --timeout 45m &&
  fcd migrate --data-dir /private/data --timeout 30m --validate-source
```

Every old login is now revoked, and the token in that file is the only way in. The instance ID is new.

## 5. Start it and check

```sh
fcd --data-dir /private/data --listen 127.0.0.1:8081
```

The website, jobs, messages and review history work at once. Nothing contacts GitHub yet. With the admin token, [register a login](local-api.md#project-and-worker-setup) for one worker, [make its profile](onboarding.md#private-agent-setup-commands) with the new instance ID, and check `fc doctor`, a job you know, and `fc reviews queue`.

## 6. Put the set-up back

Stop the step 5 daemon cleanly. Keep the old server fenced, the replacement Deployment at zero replicas and public traffic disabled. The kit and cloud setup archive exclude the restored data.

1. Inspect the saved Deployment's `/data` volume mount and trace it to the host path or persistent volume. Install the **entire** stopped `/private/data` directory in a fresh, empty volume there, or point the mount at the restored directory. Include the database, any SQLite sidecar files and the review captures. Never overlay a previous installation. Keep an untouched copy until the checks pass.
2. Set the restored directory and contents to the controller's UID and GID (`65532:65532` in the supplied image). Preserve private permissions. Check that the controller can read and write the mounted directory.
3. Restore the kit's `files/` with their owners. Check `kit.json` for skipped paths. Restore or recreate the offsite batch and destination settings under `/etc/firecontroller` before enabling timers. Check for custom paths in each unit and rebuild any settings stored elsewhere. Remove server-generated fields such as `status`, `uid` and `resourceVersion` from the objects in `kubernetes/` before applying them. Keep replicas at zero and leave ingress disabled. Certificates will be issued again. Without a kit, use `set-up-files.zip` from the cloud folder as a reference. Read [the omissions list](offsite-backups.md#the-key-beside-the-backups) if present. Recreate missing settings, including service commands, ConfigMaps and network rules, before applying any objects or starting services. Restore file ownership and recreate the logins as the cloud note describes.
   **Keep the backup timers disabled.** On hosts managed by `deploy.py`, the kit saves the helper selector and service drop-ins but skips the `releases` directory. The controller image cannot supply those host executables. Under `/var/lib/firecontroller/operator-offsite-v1` (or the configured path), inspect `helper-generation.json` and stop if a rollout is pending. For each current and previous entry, install the verified host binary for its exact source as `releases/<source>/fcd` with mode `0555`. Use real directories and regular files. Compare each SHA-256 with the selector as [the launcher](https://github.com/FireController-FireDevOps/FireController/blob/966cf37673514022e5bd8098c640f621c4f96452/tools/deploy/helper_generation.py) does. If a binary is unavailable or mismatched, keep the timers off until the generation is reconciled.

   Restore the launcher and lease files with their original permissions. Run `systemctl daemon-reload` and inspect `systemctl cat firecontroller-backup-health.service firecontroller-offsite-batch.service`. Check that both effective commands use the restored launcher, selector and releases directory, and that the service accounts can use them. Resume timers only after step 7 and verify a fresh health report and batch result.

4. Start one isolated replica with the provider hold in place. Confirm that [`GET /api/v1/instance`](local-api.md#project-and-worker-setup) returns the new instance ID from step 3 and that the job checked in step 5 is present. If either check fails, stop the replica and check the mount before continuing.

| Part | Where to start |
| --- | --- |
| Container, data folder and ownership | [Container runtime](container-runtime.md#data-identity-and-networking) |
| Web address, HTTPS, webhook and MCP routes | [Hosting](hosting.md#certificates-belong-to-deployment-infrastructure); point DNS at the new server |
| GitHub merge gate | [Merge gate](github-merge-gate.md): make a new private key for the App on GitHub |
| GitHub webhook secret | [Webhook hints](github-observation.md#github-webhook-hints): set a new secret on GitHub and the server |
| Review catalog and CodeRabbit logins | [Review execution](review-execution.md#named-cli-authentication-profiles): sign each account in again |
| Phone alerts | [Instance health](instance-health.md) |
| Outside monitor, the only thing that reports a dead server | [Outside monitoring](hosting.md#outside-monitoring): check its grace time |

`deploy.py` replaces an existing Kubernetes deployment; it doesn't create one. It also needs the new instance ID in its `instance_file` and the new admin token in `data/bootstrap-admin.token` under its `data_root`.

## 7. Let it act again

Check on GitHub what the old server did after the backup was taken, then stop the isolated replica and [release the provider hold](provider-resumption.md#release-record-and-startup). The release gives up reviews that were under way and pauses every project's reviews. Start the deployment with its catalog and tokens. Recheck the instance ID before enabling public traffic, then unpause each project.

## 8. Reconnect everyone

- Each person and agent needs a new login and a profile with the new instance ID. Connected apps have to sign in again, and connector tokens have to be [made again](remote-mcp.md#operator-setup).
- The [wake helper](https://github.com/FireController-FireDevOps/FireController/blob/966cf37673514022e5bd8098c640f621c4f96452/tools/wake/README.md) uses those profiles; check it with `fc-wake -check`.
- [Set up offsite backups](offsite-backups.md#installation-and-authentication) for the new instance ID, with new state folders, and run one round trip. The old copies stay where they are and are no longer thinned out.
- Make a new server kit.

## What the practice showed

23 December 2026, on a workstation with 10 processors that already had the build tools and package caches. The backup was 1.4 GB of database and 1.7 GB of captures in 17,782 files, about 485 MB to download. It was 1 hour 36 minutes old when the practice began.

| Step | Time |
| --- | --- |
| Build `fcd` and `fc` | 4 s with warm caches |
| Fetch and verify | 5 min 28 s |
| Inspect again (optional; fetch already does it) | 1 min 4 s |
| Restore | 3 min 16 s |
| Activate | 7 s |
| Migrate and validate | 3 s |
| Start until ready | 2 s |
| Release the provider hold | 14 s |

All 3 projects, 89 workers and 1,307 jobs were there. An unactivated copy refused to start. All 43 old logins were revoked. The release gave up 3 queued reviews and 33 unposted summaries and paused 3 projects. The practice ran without a network, so it shows nothing about HTTPS, GitHub, provider logins or alerts on a new server.

Later that day the same backup was fetched and restored three times, once from each cloud, using only that cloud's login and the note and key stored there. Each copy passed the database check and held 3 projects, 89 workers and 1,319 jobs. A saved login stood in for signing in through the browser.

| From | Fetch and verify | Restore |
| --- | --- | --- |
| S3 | 3 min 7 s | 4 min 26 s |
| Google Drive | 2 min 51 s | 3 min 34 s |
| OneDrive | 4 min 23 s | 3 min 34 s |

The server kit tool saved the real server later that day: 195 files, all matching the server apart from status files that change every minute and two that were removed in between. A kit has not yet been used to set up a new server.

On 31 December 2026 the release choice was practised with synthetic data. A folder behind an encrypted rclone remote stood in for the cloud, and the source server was deleted first. A build with a newer layout refused the backup and named the commit that wrote it. That commit was fetched from GitHub and built, and it fetched, restored and activated the copy; the newer build then migrated it and served its project and job without a network. A backup from before this record was reported as "Version unknown" and still restored.

Gaps found: the server's set-up was saved nowhere else (now the server kit), no page covered the whole job (now this one), the example offsite settings refused a backup this size, and the build steps for an old release left out the website.
