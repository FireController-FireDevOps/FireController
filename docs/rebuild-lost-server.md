# Rebuilding after a lost server

A cloud account with a backup and its recovery key is enough to restore the records on a new machine. A server kit helps restore settings and logins. Keep both private. The December 2026 rehearsal covered recovery through step 5 in isolation. Steps 6 to 8 still need a live check.

## What you need, kept away from the server

| Item | Holds | Without it |
| --- | --- | --- |
| Offsite backup | the database and review captures from the selected verified snapshot; age depends on the last successful copy | nothing can be rebuilt |
| Sign-in to one cloud account | the backups and, in the `how-to-restore` folder beside them, [their key, a note and the set-up files without secrets](offsite-backups.md#recovery-files) | use another destination |
| Server kit | the Kubernetes objects, proxy settings, GitHub App key, webhook secret, review catalog, provider logins, systemd units and host settings under `/etc/firecontroller` | each has to be made again by hand ([step 6](#6-put-the-set-up-back)) |

Keep the kit in an owner-private folder on the operator's machine. If it is lost together with the server, the records still come back, the set-up files are in the cloud folder, and the logins can be made again.

Make a new kit after changing anything in that list:

```sh
python3 tools/recovery/server_kit.py
```

It uses the [deploy settings](../tools/deploy/deploy.py), reads the server over SSH, changes nothing there, and writes `~/.config/firecontroller/recovery/server-kit-DATE.tar.gz`. Check the skipped list before relying on the kit. If the collector could not list the data root or systemd directory, restore access and collect the kit again. The 64 MiB private-file collection limit includes file and directory tar metadata, padded file payloads and the manifest, even for empty files, links and skipped paths. Kubernetes object exports are separate. If the limit is exceeded, no kit is saved. For offsite credentials, the collector follows the saved standard `/etc/firecontroller/offsite.json`, `batch.json` and `offsite-batch.json` settings and explicit destination JSON files in that same directory to the default `/var/lib/firecontroller-offsite/rclone.conf` or named `.conf` files directly in its private `rclone-configs` directory. It reports unavailable, linked or unsupported dependencies instead of walking other credential directories. Save any custom configuration or credential paths separately in private custody. The archive holds secrets.

Use a private output directory that you own, with no symbolic links in its path. The helper reads the entire compressed archive back from the open file before publishing it in that directory. It never replaces an existing kit. On Linux, publication uses the open file through `/proc/self/fd`.

Mounting the offsite store or one of its subdirectories does not add it to the kit. The collector saves only the private configuration files selected by the documented settings above. It skips files with hardlinks outside the selected settings. For hardlinks within those settings it reads the references from the saved target. If a link changes while the archive is recording its metadata, collection stops and you must start again. It skips broader mounts that would also include that store. Check the list of skipped paths for any other setup files you need to save separately.

Keep the host settings directory separate from the server data root. The kit refuses to start if either directory contains the other, including through an alias. It excludes live records, managed backups, deployment snapshots (`predeploy`) and migration rehearsals (`predeploy-work`) from setup collection, including mounted subdirectories. Check `kit.json` for omitted paths, including unsupported entries such as sockets and named pipes. Recreate these through their owning services.

Check the selected verified snapshot timestamp before restoring: failed or delayed transfers can leave an older recovery point than the normal schedule suggests.

## Rehearsing

Never let a practice copy reach the outside. [Activation](backups.md#operator-commands) and [release](provider-resumption.md) record that the old server is stopped, which is untrue in a practice, so the copy must have no way to act. Fetch the verified bundle in step 3 **before** entering the networkless sandbox, using the cloud configuration outside it and `/private/drill/fetched` as the fetch destination. Create fresh private `/private/drill/data` and `/private/drill/local` directories and place the qualified `fcd` and `fc` binaries in `/private/drill/bin`. Leave `/private/drill/data/restored` absent; restore creates the destination itself. Then run the restore portion of step 3 and steps 4 to 5 in one sandbox without a network that shows only those drill directories and the read-only system programs, for example:

```sh
bwrap --unshare-all --die-with-parent --clearenv --ro-bind /usr /usr --symlink usr/bin /bin --symlink usr/lib /lib --symlink usr/lib64 /lib64 \
  --proc /proc --dev /dev --tmpfs /tmp --bind /private/drill/data /data --bind /private/drill/local /local \
  --ro-bind /private/drill/fetched /fetched --ro-bind /private/drill/bin /app --setenv HOME /local --setenv PATH /app:/usr/bin:/bin COMMAND
```

Run the rehearsal commands with `/fetched/BACKUP_ID` as the bundle, the new child `/data/restored` as `--data-dir` for restore, activation, migration and startup, and `/local/admin-token` as the token file for activation and client checks. The `/data` bind is only the existing writable parent; restore refuses an existing destination, even an empty directory. Use `/local` for any private client profiles. Do not mount the cloud configuration or credentials in the sandbox. Before restoring or starting the daemon, prove it from inside: only the `lo` interface exists, and connecting to GitHub fails. Clients that check the copy have to run inside too. Give the daemon no token, catalog, push or remote MCP options. Delete the folder afterwards.

## 1. Stop the old server

In a real loss, make sure the old server can't come back and act beside the new one: delete it, or cut its network and revoke its GitHub App key. Two running instances can both post reviews.

## 2. Get the programs

On Linux amd64, use a fresh directory accessible only to you in place of both `/private` here and `/PRIVATE` in the cloud note. Clone the repository, then build [`fcd` and `fc`](development.md#build-and-checks) from the newest `develop`. Record its full commit; the image in step 6 must use the exact source release that completed migration and passed step 5, not whatever `develop` happens to contain later:

```sh
npm --prefix webapp ci --ignore-scripts --no-audit --no-fund
make build
python3 -I tools/install/qualified_rclone.py /private/rclone
export PATH="$PWD/bin:/private:$PATH"
```

Without the browser build, `fcd` works but its website answers 503.

## 3. Fetch and restore

Use `umask 077` before creating local files. Follow `how-to-restore/HOW-TO-RESTORE.txt` in the cloud folder. It gives the connection settings and a ready `offsite.json` for that destination. If the note is missing, write `/private/offsite.json` from the [example](../examples/offsite/offsite.json):

- Set `rclone_binary` to `/private/rclone` and `rclone_config` to `/private/rclone.conf`. Recreate the provider login and matching crypt configuration in that private file using the saved backup key and the provider account. Keep both the file and its directory private.
- Set `instance_id` to the old instance. List it with `/private/rclone --config /private/rclone.conf lsf REMOTE:`, using the encrypted remote and folder.
- `remote`: the encrypted remote and folder that contain that instance's folder.
- `state_dir`: a new private folder. `source_root` can name a folder that doesn't exist.
- `timeout`: `60m`. `max_bundle_bytes`: well above the unpacked backup, which was 3.1 GB in December 2026.

For a real recovery, fetch and restore as follows. For a rehearsal, fetch into `/private/drill/fetched` outside the sandbox, then restore from the read-only `/fetched` bind into the absent `/data/restored` child inside it as described above.

```sh
fcd backup-fetch --config /private/offsite.json --destination /private/fetched
fcd restore --bundle /private/fetched/BACKUP_ID --data-dir /private/data --timeout 45m
```

If the reader refuses a potentially older-layout backup, it does not identify the writer or layout versions. A failed cloud fetch can report `offsite_archive_invalid` and attempts to remove the new destination on failure; that error alone is not proof of incompatibility. Do not restore from a failed fetch. Follow [restoring an old backup](restore-old-backup.md) to select the exact backup ID using its receipt, identify a trusted candidate release from historical evidence, and verify the backup with that build. If no matching candidate can be established from the available evidence, stop and preserve the backup. For a verified older release, follow that guide through its restore, activation and migration steps, with these path substitutions throughout:

- Real recovery: use `/private/data` instead of `/private/restored`, and `/private/admin-token` instead of `/private/new-admin-token`.
- Rehearsal: fetch with the matching release outside the sandbox into `/private/drill/fetched`. Place the required old, intermediate and current binaries in `/private/drill/bin` so they are available under `/app` inside the sandbox. Restore from `/fetched/BACKUP_ID` into `/data/restored`, and use `/local/admin-token` instead of `/private/new-admin-token`. Keep activation, migration and checks inside the same networkless sandbox.

Generate the replacement token once using the first command in [step 4](#4-activate), with the applicable token path, before the matching release activates the copy. Use the `instance_id` and `source_instance_id` printed by that release's restore for `NEW_INSTANCE` and `SOURCE_INSTANCE` (the fenced predecessor). After activation and migration to the current release succeed, **skip this guide's step 4** and resume at [step 5](#5-start-it-and-check) with the same restored data directory, token file and new instance ID. Use the current release that completed migration.

For either restore path, keep the restore result's new `instance_id`. Allow free space for about three times the unpacked backup.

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
3. Restore the kit's `files/` with their owners and modes, including the saved directory entries; unpack into private staging first and install only the reviewed paths. Check `kit.json` for skipped paths and its `directories` list. For an older kit or directories without saved metadata, recreate the intended ownership and permissions explicitly. Verify that numeric owners map to the intended accounts on the new machine and that each service can update its own private credential files and directories before enabling it. Restore or recreate the offsite batch and destination settings under `/etc/firecontroller` before enabling timers. Check for custom paths in each unit and rebuild any settings stored elsewhere. Remove server-generated fields such as `status`, `uid` and `resourceVersion` from the objects in `kubernetes/` before applying them. Keep replicas at zero and leave ingress disabled. Certificates will be issued again. Without a kit, use `set-up-files.zip` from the cloud folder as a reference. Read [the omissions list](offsite-backups.md#recovery-files) if present. Recreate missing settings, including service commands, ConfigMaps and network rules, before applying any objects or starting services. Restore file ownership and recreate the logins as the cloud note describes.
   **Keep the backup timers disabled.** On hosts managed by `deploy.py`, the kit saves the helper selector and service drop-ins but skips the `releases` directory. The controller image cannot supply those host executables. Under `/var/lib/firecontroller/operator-offsite-v1` (or the configured path), inspect `helper-generation.json` and stop if a rollout is pending. For each current and previous entry, install the verified host binary for its exact source as `releases/<source>/fcd` with mode `0555`. Use real directories and regular files. Compare each SHA-256 with the selector as [the launcher](../tools/deploy/helper_generation.py) does. If a binary is unavailable or mismatched, keep the timers off until the generation is reconciled.

   Restore the launcher and lease files with their original permissions. Run `systemctl daemon-reload` and inspect `systemctl cat firecontroller-backup-health.service firecontroller-offsite-batch.service`. Check that both effective commands use the restored launcher, selector and releases directory, and that the service accounts can use them. Resume timers only after step 7 and verify a fresh health report and batch result.

4. Provision the controller image on the replacement host **before scaling up**. The kit does not contain the image and `make build` only produces standalone programs. Use a retained, verified image archive for the exact release that passed step 5, or build it from that full commit using the same Linux amd64 archive context, image label and digest checks as [the release builder](../tools/deploy/deploy.py). Leave the deployment stopped. If the reviewed setup needs the private managed CodeRabbit image, add `--target runtime-managed-cli` to the build; otherwise use the default target. Use Docker's containerd image store, not the classic store.

   On the build machine, in the repository:

   ```sh
   (
     set -eu
     umask 077
     SOURCE=FULL_STEP_5_SOURCE_COMMIT
     TAG="localhost/firecontroller:$SOURCE"
     git --no-replace-objects archive --output /private/image-context.tar "$SOURCE" \
       Dockerfile .dockerignore go.mod go.sum LICENSE NOTICE cmd internal webapp \
       skills/firecontroller-use/SKILL.md skills/firecontroller-use/mcp_guidance.go
     docker buildx build --platform linux/amd64 --load --provenance=false \
       --metadata-file /private/image.json -t "$TAG" \
       --label "org.opencontainers.image.revision=$SOURCE" \
       --label "org.opencontainers.image.source=https://github.com/FireController-FireDevOps/FireController" \
       - </private/image-context.tar
     DIGEST=$(jq -er '.["containerimage.digest"] | select(test("^sha256:[0-9a-f]{64}$"))' /private/image.json)
     test "$DIGEST" != "$(jq -r '.["containerimage.config.digest"]' /private/image.json)"
     docker save --output /private/image.tar "$TAG"
     printf '%s %s\n' "$SOURCE" "$DIGEST"
   )
   ```

   Transfer the archive and its recorded source and manifest digest privately to the replacement host. For the supplied k3s setup, follow [the host image import](../tools/deploy/deploy_host.py): import the archive, compare the imported tag's digest with the recorded digest, and install the explicit digest alias. These commands only provision the image; they do not start a replica.

   ```sh
   (
     set -eu
     SOURCE=FULL_STEP_5_SOURCE_COMMIT
     DIGEST=RECORDED_SHA256_MANIFEST_DIGEST
     TAG="localhost/firecontroller:$SOURCE"
     IMAGE="localhost/firecontroller@$DIGEST"
     k3s ctr -n k8s.io images import - </private/image.tar
     test "$(k3s ctr -n k8s.io images ls | awk -v tag="$TAG" '$1 == tag {print $3}')" = "$DIGEST"
     k3s ctr -n k8s.io images tag --force "$TAG" "$IMAGE"
     test "$(k3s ctr -n k8s.io images ls | awk -v image="$IMAGE" '$1 == image {print $3}')" = "$DIGEST"
     printf '%s\n' "$IMAGE"
   )
   ```

   Stop on a digest mismatch or an unqualified source; do not substitute the old image reference from the kit or a mutable tag. Set the restored controller container's `image` to the printed digest reference with `imagePullPolicy: IfNotPresent`, keeping zero replicas. Verify the image and reviewed isolation settings before starting it. Normal `deploy.py` performs a rollout; it is not the initial image import for this recovery.

5. Start one isolated replica with the provider hold in place. Confirm that [`GET /api/v1/instance`](local-api.md#project-and-worker-setup) returns the new instance ID from step 3 and that the job checked in step 5 is present. If either check fails, stop the replica and check the mount before continuing.

| Part | Where to start |
| --- | --- |
| Container, data folder and ownership | [Container runtime](../Dockerfile) |
| Web address, HTTPS, webhook and MCP routes | [Hosting](hosting.md#certificates-belong-to-deployment-infrastructure); point DNS at the new server |
| GitHub merge gate | [Merge gate](github-merge-gate.md): make a new private key for the App on GitHub |
| GitHub webhook secret | [Webhook hints](github-observation.md): set a new secret on GitHub and the server |
| Review catalog and CodeRabbit logins | [Review execution](review-execution.md): sign each account in again |
| Phone alerts | [Instance health](instance-health.md) |
| Outside monitor, the only thing that reports a dead server | Check the monitor URL and grace time against the restored settings |

`deploy.py` replaces an existing Kubernetes deployment; it doesn't create one. It also needs the new instance ID in its `instance_file` and the new admin token in `data/bootstrap-admin.token` under its `data_root`.

## 7. Let it act again

Check on GitHub what the old server did after the backup was taken, then stop the isolated replica and [release the provider hold](provider-resumption.md#release-record-and-startup). The release gives up reviews that were under way and pauses every project's reviews. Start the deployment with its catalog and tokens. Recheck the instance ID before enabling public traffic, then unpause each project.

## 8. Reconnect everyone

- Each person and agent needs a new login and a profile with the new instance ID. Connected apps have to sign in again, and connector tokens have to be [made again](remote-mcp.md#operator-setup).
- The [wake helper](worker-wake.md) uses those profiles; check it with `fc-wake -check`.
- [Set up offsite backups](offsite-backups.md#installation-and-authentication) for the new instance ID, with new state folders, and run one round trip. The old copies stay where they are and are no longer thinned out.
- Make a new server kit.
